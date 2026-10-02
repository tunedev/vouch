// Package logx writes structured JSON logs whose records carry attributes accumulated on the context.
package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

type ctxKey struct{}

// With returns ctx carrying args, slog key-value pairs, in addition to those it already carries.
func With(ctx context.Context, args ...any) context.Context {
	prev, _ := ctx.Value(ctxKey{}).([]any)
	return context.WithValue(ctx, ctxKey{}, append(prev[:len(prev):len(prev)], args...))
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

// Open appends to <home>/logs/vouch.jsonl and makes it the default slog destination.
func Open(home string, level slog.Level) (io.Closer, error) {
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "vouch.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	slog.SetDefault(slog.New(NewHandler(f, level)))
	return f, nil
}
