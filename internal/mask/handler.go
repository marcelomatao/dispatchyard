package mask

import (
	"context"
	"fmt"
	"log/slog"
)

// handler masks records before passing them to the next handler.
type handler struct {
	next slog.Handler
}

var _ slog.Handler = (*handler)(nil)

// NewHandler returns a slog.Handler that masks secrets in every record before
// next sees it: the message, every attribute key and string value, values
// inside groups, values from a slog.LogValuer, errors, fmt.Stringers, byte
// slices, and any other value whose printed form holds a secret. Attributes
// added with WithAttrs are masked once, when they are added.
func NewHandler(next slog.Handler) slog.Handler {
	return &handler{next: next}
}

// Enabled reports whether the next handler handles records at level.
func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle masks r and passes the masked copy to the next handler.
func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	masked := slog.NewRecord(r.Time, r.Level, Mask(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		masked.AddAttrs(maskAttr(a))
		return true
	})
	return h.next.Handle(ctx, masked)
}

// WithAttrs returns a handler whose next handler has the masked attrs.
func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &handler{next: h.next.WithAttrs(maskAttrs(attrs))}
}

// WithGroup returns a handler whose next handler opens the group name.
func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{next: h.next.WithGroup(Mask(name))}
}

func maskAttrs(attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = maskAttr(a)
	}
	return out
}

// maskAttr returns a with its key and value masked. A value that only its
// printed form can show a secret in, such as an error or a struct, is
// replaced by its masked printed form when that differs.
func maskAttr(a slog.Attr) slog.Attr {
	key := Mask(a.Key)
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(key, Mask(v.String()))
	case slog.KindGroup:
		return slog.Attr{Key: key, Value: slog.GroupValue(maskAttrs(v.Group())...)}
	case slog.KindAny:
		// %+v prints an error by its Error method and a Stringer by String.
		text := fmt.Sprintf("%+v", v.Any())
		if b, ok := v.Any().([]byte); ok {
			text = string(b)
		}
		if m := Mask(text); m != text {
			return slog.String(key, m)
		}
		return slog.Attr{Key: key, Value: v}
	default:
		return slog.Attr{Key: key, Value: v}
	}
}
