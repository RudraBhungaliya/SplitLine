package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/RudraBhungaliya/SplitLine/internal/cassette"
	"github.com/RudraBhungaliya/SplitLine/internal/diff"
	"github.com/RudraBhungaliya/SplitLine/internal/replay"
	"github.com/RudraBhungaliya/SplitLine/pkg/api"
	"github.com/spf13/cobra"
)

const (
	maxReplayBody = 16 << 20 // no recorded body is larger
	lagWarning    = time.Second
)

func newReplayCmd() *cobra.Command {
	var (
		files, headers                  []string
		target, rate, rulesPath, format string
		compare                         bool
		concurrency                     int
		timeout                         time.Duration
	)
	cmd := &cobra.Command{
		Use:   "replay",
		Short: "Send recorded requests to a target and report regressions",
		Long: "Send recorded requests to a target and report regressions.\n\n" +
			"Every recorded request is sent, including those that change data, so point\n" +
			"--target at a system where that is safe.\n\n" +
			"Exits with 0 if the replay passed, 1 if it found a regression and 2 if it\n" +
			"could not run. Regressions are failed requests, server errors that are not in\n" +
			"the recording and, with --diff, any response that differs.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "text" && format != "json" {
				return fmt.Errorf("--format %q must be text or json", format)
			}
			if concurrency < 1 || timeout <= 0 {
				return errors.New("--concurrency and --timeout must be positive")
			}
			if rulesPath != "" && !compare {
				return errors.New("--rules needs --diff")
			}
			opt := replay.Options{Concurrency: concurrency, Timeout: timeout, MaxBody: maxReplayBody, Header: make(http.Header)}
			var err error
			if opt.Target, err = url.Parse(target); err != nil {
				return err
			}
			if s := opt.Target.Scheme; (s != "http" && s != "https") || opt.Target.Hostname() == "" {
				return fmt.Errorf("--target %q must be an absolute http or https URL", target)
			}
			if opt.Rate, err = replay.ParseRate(rate); err != nil {
				return err
			}
			for _, h := range headers {
				name, value, ok := strings.Cut(h, ":")
				if !ok {
					return errors.New(`--header must look like "Name: value"`) // not echoed, as it may be a secret
				}
				opt.Header.Add(strings.TrimSpace(name), strings.TrimSpace(value))
			}
			check := &regressions{}
			if compare {
				check.comparer = new(diff.Comparer)
				if rulesPath != "" {
					if check.comparer, err = diff.LoadRules(rulesPath); err != nil {
						return err
					}
				}
				check.comparer = check.comparer.WithWildcard(cassette.Redacted)
			}
			opt.OnResult = check.add

			src, err := openCassettes(files)
			if err != nil {
				return err
			}
			defer src.close()

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			report, runErr := replay.Run(ctx, src, opt)
			if errors.Is(runErr, io.ErrUnexpectedEOF) {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: a recording ends in the middle of a request, as after a crash")
				runErr = nil
			}
			result := check.verdict(report)
			if format == "json" {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				err = enc.Encode(result)
			} else {
				err = result.writeText(cmd.OutOrStdout())
			}
			switch {
			case runErr != nil:
				return runErr
			case err != nil:
				return err
			case report.Sent == 0:
				return errors.New("the recording has no request that can be replayed")
			case !result.Pass:
				return errRegression
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringArrayVarP(&files, "file", "f", nil, "cassette file; repeat it for a rotated recording")
	f.StringVar(&target, "target", "", "base URL to send the requests to")
	f.StringVar(&rate, "rate", "1x", "speed such as 10x, fixed rate such as 200rps, or burst")
	f.BoolVar(&compare, "diff", false, "compare the responses with the recorded ones")
	f.StringVar(&rulesPath, "rules", "", "YAML file with expected differences, for --diff")
	f.IntVar(&concurrency, "concurrency", 64, "most requests in flight")
	f.DurationVar(&timeout, "timeout", 30*time.Second, "limit for one request")
	f.StringArrayVar(&headers, "header", nil, `header to set on every request, such as "Authorization: Bearer x"`)
	f.StringVar(&format, "format", "text", "output format: text or json")
	cmd.MarkFlagRequired("file")
	cmd.MarkFlagRequired("target")
	return cmd
}

// cassettes reads several files as one recording.
type cassettes struct {
	files   []*os.File
	readers []*cassette.Reader
	started time.Time
}

func openCassettes(paths []string) (*cassettes, error) {
	c := &cassettes{}
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			c.close()
			return nil, err
		}
		c.files = append(c.files, f)
		r, err := cassette.NewReader(f)
		if err != nil {
			c.close()
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		c.readers = append(c.readers, r)
	}
	slices.SortStableFunc(c.readers, func(a, b *cassette.Reader) int { return a.Started.Compare(b.Started) })
	c.started = c.readers[0].Started
	return c, nil
}

func (c *cassettes) Next() (*api.CassetteFrame, error) {
	for len(c.readers) > 0 {
		f, err := c.readers[0].Next()
		if err == nil {
			f.Offset += c.readers[0].Started.Sub(c.started)
			return f, nil
		}
		if err != io.EOF {
			return nil, err
		}
		c.readers = c.readers[1:]
	}
	return nil, io.EOF
}

func (c *cassettes) close() {
	for _, f := range c.files {
		f.Close()
	}
}

// regressions compares results with the recording.
type regressions struct {
	comparer *diff.Comparer // nil without --diff

	mu           sync.Mutex
	serverErrors int
	compared     int
	drift        diff.Summary
	firstError   error
}

func (r *regressions) add(f *api.CassetteFrame, got replay.Result) {
	var result api.DiffResult
	if r.comparer != nil && got.Err == nil {
		want := f.Response
		result = r.comparer.Compare(
			diff.Response{Status: want.Status, Header: want.Header, Body: want.Body, BodyUnknown: want.BodyOmitted, Latency: want.Latency},
			diff.Response{Status: got.Status, Header: got.Header, Body: got.Body, BodyUnknown: got.Truncated, Latency: got.Latency},
		)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if got.Err != nil {
		if r.firstError == nil {
			r.firstError = got.Err
		}
		return
	}
	if got.Status >= 500 && f.Response.Status < 500 {
		r.serverErrors++
	}
	if r.comparer != nil {
		r.compared++
		if !result.Match {
			r.drift.Add(result)
		}
	}
}

// verdict is the complete outcome of a replay.
type verdict struct {
	Pass bool `json:"pass"`
	replay.Report
	FirstError      string     `json:"first_error,omitempty"`
	NewServerErrors int        `json:"new_server_errors"`
	Diff            *diffStats `json:"diff,omitempty"`
}

type diffStats struct {
	Compared   int      `json:"compared"`
	Drifted    int64    `json:"drifted"`
	MostCommon []string `json:"most_common"`
}

func (r *regressions) verdict(report replay.Report) verdict {
	v := verdict{Report: report, NewServerErrors: r.serverErrors}
	if r.firstError != nil {
		v.FirstError = r.firstError.Error()
	}
	if r.comparer != nil {
		v.Diff = &diffStats{Compared: r.compared, Drifted: r.drift.Responses, MostCommon: r.drift.Top(10)}
	}
	v.Pass = report.Sent > 0 && report.Errors == 0 && r.serverErrors == 0 && r.drift.Responses == 0
	return v
}

func (v verdict) writeText(w io.Writer) error {
	round := func(d time.Duration) time.Duration { return d.Round(10 * time.Microsecond) }
	var b strings.Builder
	fmt.Fprintf(&b, "sent      %d requests in %v", v.Sent, v.Duration.Round(time.Millisecond))
	if v.Skipped > 0 {
		fmt.Fprintf(&b, ", skipped %d without a recorded body", v.Skipped)
	}
	b.WriteString("\nstatuses ")
	for _, status := range slices.Sorted(maps.Keys(v.Statuses)) {
		fmt.Fprintf(&b, " %d: %d", status, v.Statuses[status])
	}
	fmt.Fprintf(&b, "\nlatency   p50 %v  p95 %v  p99 %v\n", round(v.P50), round(v.P95), round(v.P99))
	if v.MaxLag > lagWarning {
		fmt.Fprintf(&b, "warning   fell up to %v behind the requested rate\n", v.MaxLag.Round(time.Millisecond))
	}
	if v.Errors > 0 {
		fmt.Fprintf(&b, "errors    %d, first: %s\n", v.Errors, v.FirstError)
	}
	if v.NewServerErrors > 0 {
		fmt.Fprintf(&b, "5xx       %d that are not in the recording\n", v.NewServerErrors)
	}
	if v.Diff != nil {
		fmt.Fprintf(&b, "drift     %d of %d responses differ\n", v.Diff.Drifted, v.Diff.Compared)
		for _, line := range v.Diff.MostCommon {
			b.WriteString("          " + line + "\n")
		}
	}
	if v.Pass {
		b.WriteString("PASS\n")
	} else {
		b.WriteString("FAIL\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}
