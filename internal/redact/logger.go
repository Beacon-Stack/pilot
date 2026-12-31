package redact

import (
	"context"
	"log/slog"
	"net/url"
	"regexp"
)

// Logger returns a logger that writes through l with addresses and
// credentials taken out of every message and field first. It is the last
// guard, for errors and strings made by code that did not redact them
// itself (http.Client puts the full URL in its errors).
//
// A URL keeps its scheme and host only. Fields named like a credential
// lose their value. File paths, titles and ids are left alone.
func Logger(l *slog.Logger) *slog.Logger {
	return slog.New(handler{next: l.Handler()})
}

var (
	// An address of any scheme, up to the first character that can't be in
	// one. The user part is dropped with the path.
	addressRE = regexp.MustCompile(`(?i)\b((?:https?|udp|wss?)://)(?:[^\s/?#"'<>]*@)?([^\s/?#"'<>]*)[^\s"'<>]*`)
	// A magnet link lists trackers, and private trackers put the user's
	// passkey in theirs.
	magnetRE = regexp.MustCompile(`(?i)\bmagnet:\?[^\s"'<>]+`)
	headerRE = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization|(?:set-)?cookie)(\s*[:=]\s*)[^\r\n"]+`)
	pairRE   = regexp.MustCompile(`(?i)\b(` + fieldNames + `)=[^\s&"',;]+`)
	jsonRE   = regexp.MustCompile(`(?i)"(` + fieldNames + `)"\s*:\s*"[^"]*"`)
	fieldRE  = regexp.MustCompile(`(?i)^(` + fieldNames + `|authorization|cookie)$`)
)

const fieldNames = `api[_-]?key|x-api-key|x-plex-token|x-emby-token|token|access_token|passkey|torrent_pass|authkey|rsskey|password|passwd|secret|sid`

// Text returns s with every address reduced to its scheme and host, and
// every credential it can recognise replaced by Placeholder.
func Text(s string) string {
	s = magnetRE.ReplaceAllString(s, "magnet:("+Placeholder+")")
	s = addressRE.ReplaceAllString(s, "$1$2")
	s = headerRE.ReplaceAllString(s, "$1$2"+Placeholder)
	s = pairRE.ReplaceAllString(s, "$1="+Placeholder)
	return jsonRE.ReplaceAllString(s, `"$1":"`+Placeholder+`"`)
}

type handler struct{ next slog.Handler }

func (h handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h handler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, Text(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(attr(a))
		return true
	})
	return h.next.Handle(ctx, out)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = attr(a)
	}
	return handler{next: h.next.WithAttrs(clean)}
}

func (h handler) WithGroup(name string) slog.Handler {
	return handler{next: h.next.WithGroup(name)}
}

func attr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		if fieldRE.MatchString(a.Key) && v.String() != "" {
			return slog.String(a.Key, Placeholder)
		}
		return slog.String(a.Key, Text(v.String()))
	case slog.KindGroup:
		group := v.Group()
		clean := make([]slog.Attr, len(group))
		for i, g := range group {
			clean[i] = attr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(clean...)}
	case slog.KindAny:
		switch x := v.Any().(type) {
		case error:
			return slog.String(a.Key, Text(x.Error()))
		case *url.URL:
			if x != nil {
				return slog.String(a.Key, Text(x.String()))
			}
		case []string:
			clean := make([]string, len(x))
			for i, s := range x {
				clean[i] = Text(s)
			}
			return slog.Any(a.Key, clean)
		}
	default: // numbers, booleans and times hold no address or key
	}
	return slog.Attr{Key: a.Key, Value: v}
}
