package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
)

// Validate reports every problem in the configuration, not only the first.
func (c *Config) Validate() error {
	return errors.Join(
		c.validateListen(),
		c.validateUpstreams(),
	)
}

func (c *Config) validateListen() error {
	_, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("listen: invalid port %q", port)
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
		}
	}
	return errors.Join(errs...)
}

func validateTarget(target string) error {
	u, err := url.Parse(target)
	if err != nil {
		return err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%q must be an absolute http or https URL", target)
	}
	return nil
}
