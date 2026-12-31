package redact

import (
	"bytes"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
)

func TestLoggerRemovesAddressesAndCredentials(t *testing.T) {
	const key = "s3cr3tKEYvalue"
	var buf bytes.Buffer
	logger := Logger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	urlErr := &url.Error{Op: "Get", URL: "http://user:" + key + "@prowlarr:9696/3/api?apikey=" + key + "&t=search", Err: errors.New("connection refused")}
	logger.With("base", "http://haul:8484/x?token="+key).Warn("fetching https://idx.example/dl/"+key+".torrent",
		"error", urlErr,
		"api_key", key,
		"magnet", "magnet:?xt=urn:btih:abc&tr=https://tracker.example/"+key+"/announce",
		"body", `{"password":"`+key+`"} token=`+key+" Authorization: Bearer "+key,
		slog.Group("inner", "error", urlErr, "password", key),
		"urls", []string{"http://a.example/" + key},
		"path", "/media/tv/Show (2020)/Show - S01E01.mkv",
	)

	out := buf.String()
	if strings.Contains(out, key) {
		t.Fatalf("the credential is in the log: %s", out)
	}
	for _, want := range []string{"http://prowlarr:9696", "connection refused", "http://haul:8484", "/media/tv/Show (2020)/Show - S01E01.mkv"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lost %q: %s", want, out)
		}
	}
}

func TestTextLeavesPlainMessagesAlone(t *testing.T) {
	for _, s := range []string{
		"torznab: empty response body — check the API key and indexer URL",
		"Show.S01E01.1080p.WEB-DL: not an upgrade",
		"password is wrong",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text(%q) = %q", s, got)
		}
	}
}
