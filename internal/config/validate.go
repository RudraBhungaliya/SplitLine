package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Validate reports every problem in the configuration, not only the first.
func (c *Config) Validate() error {
	return errors.Join(
		c.validateListen(),
		c.validateTLS(),
		c.Timeouts.validate(),
		c.Shadowing.validate(),
		c.validateUpstreams(),
		c.validateRoutes(),
		c.validateDiff(),
		c.validateRecording(),
		c.Logging.validate(),
	)
}

func (c *Config) validateListen() error {
	err := validateAddress("listen", c.Listen)
	if c.Admin != "" {
		err = errors.Join(err, validateAddress("admin", c.Admin))
	}
	return err
}

func validateAddress(at, address string) error {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%s: %w", at, err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("%s: invalid port %q", at, port)
	}
	return nil
}

func (c *Config) validateTLS() error {
	if c.TLS != nil && (c.TLS.CACert == "" || c.TLS.CAKey == "") {
		return errors.New("tls: ca_cert and ca_key are both required")
	}
	return nil
}

func (t *Timeouts) validate() error {
	return errors.Join(
		validateTimeout("timeouts.read_header", t.ReadHeader),
		validateTimeout("timeouts.connect", t.Connect),
		validateTimeout("timeouts.response_header", t.ResponseHeader),
		validateTimeout("timeouts.idle", t.Idle),
		validateTimeout("timeouts.shutdown", t.Shutdown),
	)
}

func (s *Shadowing) validate() error {
	var errs []error
	if s.Workers < 1 || s.Queue < 1 || s.MaxMemory < 1 {
		errs = append(errs, errors.New("shadowing: workers, queue and max_memory_bytes must be at least 1"))
	}
	if s.Drop != DropNewest && s.Drop != DropOldest {
		errs = append(errs, fmt.Errorf("shadowing: drop %q must be %s or %s", s.Drop, DropNewest, DropOldest))
	}
	return errors.Join(append(errs, validateTimeout("shadowing.timeout", s.Timeout))...)
}

func validateTimeout(at string, d time.Duration) error {
	if d <= 0 {
		return fmt.Errorf("%s: %v must be positive", at, d)
	}
	return nil
}

func (c *Config) validateUpstreams() error {
	if len(c.Upstreams) == 0 {
		return errors.New("upstreams: at least one is required")
	}
	var errs []error
	seen := make(map[string]bool)
	for i, u := range c.Upstreams {
		at := fmt.Sprintf("upstreams[%d]", i)
		if u.Name == "" {
			errs = append(errs, fmt.Errorf("%s: name is required", at))
		} else if seen[u.Name] {
			errs = append(errs, fmt.Errorf("%s: duplicate name %q", at, u.Name))
		}
		seen[u.Name] = true

		if len(u.Targets) == 0 {
			errs = append(errs, fmt.Errorf("%s: at least one target is required", at))
		}
		for j, target := range u.Targets {
			if err := validateTarget(target); err != nil {
				errs = append(errs, fmt.Errorf("%s.targets[%d]: %w", at, j, err))
			}
			if slices.Contains(u.Targets[:j], target) {
				errs = append(errs, fmt.Errorf("%s.targets[%d]: %s is listed twice", at, j, target))
			}
		}
		if u.Balance != "" && u.Balance != RoundRobin && u.Balance != EWMA {
			errs = append(errs, fmt.Errorf("%s: balance %q must be %s or %s", at, u.Balance, RoundRobin, EWMA))
		}
		if u.Retries < 0 || (u.Retries > 0 && u.Retries >= len(u.Targets)) {
			errs = append(errs, fmt.Errorf("%s: retries %d must be below the number of targets, because each retry uses another one", at, u.Retries))
		}
		if cb := u.CircuitBreaker; cb != nil {
			if cb.Failures < 1 {
				errs = append(errs, fmt.Errorf("%s.circuit_breaker: failures must be at least 1", at))
			}
			if err := validateTimeout(at+".circuit_breaker.cooldown", cb.Cooldown); err != nil {
				errs = append(errs, err)
			}
		}
		if hc := u.HealthCheck; hc != nil {
			errs = append(errs, hc.validate(at+".health_check"))
		}
	}
	return errors.Join(errs...)
}

func (hc *HealthCheck) validate(at string) error {
	var pathErr error
	// A path that starts with // would name another host.
	if u, err := url.Parse(hc.Path); err != nil || u.Host != "" || !strings.HasPrefix(hc.Path, "/") {
		pathErr = fmt.Errorf("%s: path %q must be a URL path that starts with /", at, hc.Path)
	}
	return errors.Join(
		pathErr,
		validateTimeout(at+".interval", hc.Interval),
		validateTimeout(at+".timeout", hc.Timeout),
	)
}

func validateTarget(target string) error {
	u, err := url.Parse(target)
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%q must be an absolute http or https URL", target)
	}
	if u.User != nil {
		// Not echoed, because the URL holds a password.
		return errors.New("credentials in a target URL are not supported")
	}
	return nil
}

func (c *Config) validateRoutes() error {
	if len(c.Routes) == 0 {
		return errors.New("routes: at least one is required")
	}
	upstreams := make(map[string]bool)
	for _, u := range c.Upstreams {
		upstreams[u.Name] = true
	}
	var errs []error
	seen := make(map[string]bool)
	for i, r := range c.Routes {
		at := fmt.Sprintf("routes[%d]", i)
		if !strings.HasPrefix(r.PathPrefix, "/") {
			errs = append(errs, fmt.Errorf("%s: path_prefix %q must start with /", at, r.PathPrefix))
		}
		if strings.ContainsAny(r.Host, ":/*") {
			errs = append(errs, fmt.Errorf("%s: host %q must be a plain host name without scheme, port or wildcard", at, r.Host))
		}
		if r.Timeout != 0 {
			if err := validateTimeout(at+".timeout", r.Timeout); err != nil {
				errs = append(errs, err)
			}
		}
		key := strings.ToLower(r.Host) + r.PathPrefix
		if seen[key] {
			errs = append(errs, fmt.Errorf("%s: duplicate host and path_prefix %q", at, key))
		}
		seen[key] = true

		if !upstreams[r.Upstream] {
			errs = append(errs, fmt.Errorf("%s: unknown upstream %q", at, r.Upstream))
		}
		if r.Shadow == nil {
			continue
		}
		if !upstreams[r.Shadow.Upstream] {
			errs = append(errs, fmt.Errorf("%s.shadow: unknown upstream %q", at, r.Shadow.Upstream))
		} else if r.Shadow.Upstream == r.Upstream {
			// Shadowing to the primary would run every sampled write twice.
			errs = append(errs, fmt.Errorf("%s.shadow: upstream must differ from the primary %q", at, r.Upstream))
		}
		// Written as a negation so that NaN is rejected too.
		if p := r.Shadow.SamplePercent; !(p > 0 && p <= 100) {
			errs = append(errs, fmt.Errorf("%s.shadow: sample_percent %v must be above 0 and at most 100", at, p))
		}
		if r.Shadow.MaxBodyBytes < 0 {
			errs = append(errs, fmt.Errorf("%s.shadow: max_body_bytes must not be negative", at))
		}
		errs = append(errs,
			validateHeaders(at+".shadow.match_headers", r.Shadow.MatchHeaders),
			validateHeaders(at+".shadow.set_headers", r.Shadow.SetHeaders))
	}
	return errors.Join(errs...)
}

var headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")

func validateHeaders(at string, headers map[string]string) error {
	var errs []error
	for name, value := range headers {
		// Go keeps Host apart from the other headers, so it would have no effect.
		if !headerName.MatchString(name) || strings.EqualFold(name, "Host") {
			errs = append(errs, fmt.Errorf("%s: header name %q is not allowed", at, name))
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			errs = append(errs, fmt.Errorf("%s: the value of %s contains a line break or NUL", at, name))
		}
	}
	return errors.Join(errs...)
}

func (c *Config) validateDiff() error {
	if _, err := c.Diff.Compile(); err != nil {
		return fmt.Errorf("diff:\n%w", err)
	}
	return nil
}

func (c *Config) validateRecording() error {
	if err := c.Recording.Validate(); err != nil {
		return fmt.Errorf("recording:\n%w", err)
	}
	return nil
}

func (l *Logging) validate() error {
	var errs []error
	if l.Format != "text" && l.Format != "json" {
		errs = append(errs, fmt.Errorf("logging: format %q must be text or json", l.Format))
	}
	if p := l.SamplePercent; !(p > 0 && p <= 100) {
		errs = append(errs, fmt.Errorf("logging: sample_percent %v must be above 0 and at most 100", p))
	}
	return errors.Join(errs...)
}
