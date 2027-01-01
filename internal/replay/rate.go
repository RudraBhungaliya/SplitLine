package replay

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Rate decides when each request is sent. The zero value sends everything as
// fast as the concurrency limit allows.
type Rate struct {
	Speed float64 // multiplies the recorded pace
	RPS   float64 // a fixed rate that ignores the recorded pace
}

// ParseRate reads a speed such as 1x or 0.5x, a fixed rate such as 200rps, or
// burst.
func ParseRate(s string) (Rate, error) {
	if s == "burst" {
		return Rate{}, nil
	}
	number, isRPS := strings.CutSuffix(s, "rps")
	if !isRPS {
		var isSpeed bool
		if number, isSpeed = strings.CutSuffix(s, "x"); !isSpeed {
			number = ""
		}
	}
	// The bounds also exclude NaN and values that overflow a time.Duration.
	v, err := strconv.ParseFloat(number, 64)
	if err != nil || !(v >= 0.001 && v <= 1e6) {
		return Rate{}, fmt.Errorf("rate %q must be a speed such as 10x, a fixed rate such as 200rps, or burst", s)
	}
	if isRPS {
		return Rate{RPS: v}, nil
	}
	return Rate{Speed: v}, nil
}

// due returns when to send the nth request, relative to the start of the
// replay. offset is its recorded time after the first request.
func (r Rate) due(n int, offset time.Duration) time.Duration {
	switch {
	case r.RPS > 0:
		return time.Duration(float64(n) / r.RPS * float64(time.Second))
	case r.Speed > 0:
		return time.Duration(float64(offset) / r.Speed)
	}
	return 0
}
