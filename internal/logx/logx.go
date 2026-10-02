// Package logx writes structured JSON logs whose records carry attributes accumulated on the context.
package logx

import (
	"context"
	"io"
	"log/slog"
	"slices"
)

type ctxKey struct{}

// With returns ctx carrying args, slog key-value pairs, in addition to those it already carries.
// A key ctx already carries takes the new value.
func With(ctx context.Context, args ...any) context.Context {
	prev, _ := ctx.Value(ctxKey{}).([]any)
	out := slices.Clone(prev)
	for i := 0; i+1 < len(args); i += 2 {
		if j := keyIndex(out, args[i]); j >= 0 {
			out[j+1] = args[i+1]
		} else {
			out = append(out, args[i], args[i+1])
		}
	}
	return context.WithValue(ctx, ctxKey{}, out)
}

func keyIndex(pairs []any, key any) int {
	for j := 0; j+1 < len(pairs); j += 2 {
		if pairs[j] == key {
			return j
		}
	}
	return -1
}

type handler struct{ slog.Handler }

func (h handler) Handle(ctx context.Context, r slog.Record) error {
	if args, ok := ctx.Value(ctxKey{}).([]any); ok {
		r = r.Clone()
		r.Add(args...)
	}
	return h.Handler.Handle(ctx, r)
}

func (h handler) WithAttrs(as []slog.Attr) slog.Handler { return handler{h.Handler.WithAttrs(as)} }
func (h handler) WithGroup(name string) slog.Handler    { return handler{h.Handler.WithGroup(name)} }

// NewHandler writes one JSON object per record at level and above, including the context's attributes.
func NewHandler(w io.Writer, level slog.Level) slog.Handler {
	return handler{slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})}
}
