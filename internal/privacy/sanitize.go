// Package privacy removes personal and device-unique information from text
// before it is logged, shown in diagnostics or exported.
//
// It is the single sanitiser for the whole project. The service is written
// so that such data is not collected in the first place (the serial number
// is never read); this package is the second line of defence for text that
// comes from the operating system, such as error messages with file paths.
package privacy

import (
	"context"
	"log/slog"
	"os"
	"os/user"
	"regexp"
	"strings"
)

type rule struct {
	re   *regexp.Regexp
	with string
}

// Order matters: longer, more specific patterns run first.
var rules = []rule{
	// Home directories on macOS and Linux, with the user name.
	{regexp.MustCompile(`/(Users|home)/[^/\s"':]+`), "~"},
	{regexp.MustCompile(`/private/var/folders/[^\s"':]+`), "<temp-path>"},
	// Email addresses.
	{regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`), "<email>"},
	// UUIDs (hardware UUIDs, device UIDs).
	{regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`), "<uuid>"},
	// MAC addresses.
	{regexp.MustCompile(`(?i)\b[0-9a-f]{2}([:-][0-9a-f]{2}){5}\b`), "<mac>"},
	// IPv4 addresses, except loopback which identifies nobody.
	{regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`), "<ip>"},
	// Serial numbers written as "serial: X", "Serial Number = X", "SN: X".
	// A separator is required, so prose such as "serial numbers" is left alone.
	{regexp.MustCompile(`(?i)\b(i?serial(?:[ _-]?(?:number|no|num))?|s/?n)(["']?\s*[:=#]\s*["']?)[A-Za-z0-9][A-Za-z0-9_-]{3,}`), "$1$2<serial>"},
	// lsusb layout: "iSerial  3 VALUE" (label, descriptor index, value).
	{regexp.MustCompile(`(?i)\b(iSerial\s+\d+\s+)\S+`), "$1<serial>"},
	// USB location IDs and IORegistry entry IDs: 0x followed by 8 or more hex digits.
	{regexp.MustCompile(`(?i)\b0x[0-9a-f]{8,16}\b`), "<id>"},
	// IORegistry names carry the location: the device name, an at sign, then 8 hex digits.
	{regexp.MustCompile(`(?i)@[0-9a-f]{8}\b`), "@<location>"},
}

const loopbackPlaceholder = "\x00loopback\x00"

var (
	userName string
	hostName string
)

func init() {
	if u, err := user.Current(); err == nil {
		userName = u.Username
	}
	if h, err := os.Hostname(); err == nil {
		hostName = strings.TrimSuffix(h, ".local")
	}
}

// Sanitize returns s with personal and device-unique values masked.
func Sanitize(s string) string {
	return sanitize(s, userName, hostName)
}

func sanitize(s, userName, hostName string) string {
	if s == "" {
		return s
	}
	s = strings.ReplaceAll(s, "127.0.0.1", loopbackPlaceholder)
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.with)
	}
	s = strings.ReplaceAll(s, loopbackPlaceholder, "127.0.0.1")
	// The user and host name on their own, outside a path. Short names are
	// skipped because they would match ordinary words.
	if len(userName) >= 4 {
		s = replaceWord(s, userName, "<user>")
	}
	if len(hostName) >= 4 {
		s = replaceWord(s, hostName, "<host>")
	}
	return s
}

func replaceWord(s, word, with string) string {
	re, err := regexp.Compile(`(?i)\b` + regexp.QuoteMeta(word) + `\b`)
	if err != nil {
		return s
	}
	return re.ReplaceAllString(s, with)
}

// Handler wraps a slog handler so every message and string attribute is
// sanitised before it is written.
type Handler struct{ slog.Handler }

// NewHandler returns a sanitising wrapper around h.
func NewHandler(h slog.Handler) *Handler { return &Handler{h} }

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, Sanitize(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(cleanAttr(a))
		return true
	})
	return h.Handler.Handle(ctx, clean)
}

// WithAttrs implements slog.Handler.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	out := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		out[i] = cleanAttr(a)
	}
	return &Handler{h.Handler.WithAttrs(out)}
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{h.Handler.WithGroup(name)}
}

func cleanAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Sanitize(v.String()))
	case slog.KindGroup:
		in := v.Group()
		out := make([]any, len(in))
		for i, g := range in {
			out[i] = cleanAttr(g)
		}
		return slog.Group(a.Key, out...)
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return slog.String(a.Key, Sanitize(err.Error()))
		}
		if s, ok := v.Any().(interface{ String() string }); ok {
			return slog.String(a.Key, Sanitize(s.String()))
		}
	}
	return a
}
