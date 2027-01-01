package proxy

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"

	"github.com/RudraBhungaliya/SplitLine/internal/config"
)

// Serve accepts connections on ln until ctx is done, then lets requests in
// flight finish for up to timeouts.Shutdown. It closes ln. HTTP/1.1 and HTTP/2
// are both served, with TLS if tlsConfig is not nil.
func Serve(ctx context.Context, ln net.Listener, h http.Handler, tlsConfig *tls.Config, timeouts config.Timeouts) error {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)

	// Requests outlive ctx so that they can drain. Canceling their context at
	// the end closes upgraded connections, which Shutdown does not track.
	requests, cancelRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequests()

	srv := &http.Server{
		Handler:           h,
		TLSConfig:         tlsConfig,
		Protocols:         protocols,
		ReadHeaderTimeout: timeouts.ReadHeader,
		IdleTimeout:       timeouts.Idle,
		BaseContext:       func(net.Listener) context.Context { return requests },
	}
	served := make(chan error, 1)
	go func() {
		if tlsConfig != nil {
			served <- srv.ServeTLS(ln, "", "")
		} else {
			served <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	drain, cancelDrain := context.WithTimeout(requests, timeouts.Shutdown)
	defer cancelDrain()
	err := srv.Shutdown(drain)
	if err != nil {
		srv.Close()
		err = fmt.Errorf("requests were cut off after %v: %w", timeouts.Shutdown, err)
	}
	<-served
	return err
}
