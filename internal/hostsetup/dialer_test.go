package hostsetup

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestDialer(t *testing.T) {
	mine := errors.New("mine")
	ctx := WithDialer(t.Context(), func(context.Context, string, string) (net.Conn, error) { return nil, mine })
	if _, err := dialerOf(ctx)(ctx, "tcp", "x:1"); !errors.Is(err, mine) {
		t.Error(err)
	}
	if dialerOf(t.Context()) == nil {
		t.Error("no way without one")
	}
}
