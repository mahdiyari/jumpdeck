// Package progress carries a step reporter through a context, so slow work (connecting to a host, installing the
// agent) can be shown to the user while it happens.
package progress

import (
	"context"
	"fmt"
)

type key struct{}

// With returns ctx reporting steps to f. f may be called from any goroutine.
func With(ctx context.Context, f func(step string)) context.Context {
	return context.WithValue(ctx, key{}, f)
}

// Step reports the step starting now; a no-op unless the context came from With.
func Step(ctx context.Context, format string, a ...any) {
	if f, ok := ctx.Value(key{}).(func(string)); ok {
		f(fmt.Sprintf(format, a...))
	}
}
