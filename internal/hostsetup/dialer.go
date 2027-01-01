package hostsetup

import (
	"context"
	"net"
)

type dialerKey struct{}

// Dialer opens a connection.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// WithDialer makes HostKey, Trust and CopyKeyAs connect with d: to a server that is only
// reached through another one.
func WithDialer(ctx context.Context, d Dialer) context.Context {
	return context.WithValue(ctx, dialerKey{}, d)
}

func dialerOf(ctx context.Context) Dialer {
	if d, ok := ctx.Value(dialerKey{}).(Dialer); ok && d != nil {
		return d
	}
	return (&net.Dialer{}).DialContext
}
