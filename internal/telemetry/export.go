package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ar4mirez/lucy/internal/eventstore"
	"github.com/ar4mirez/lucy/internal/pathguard"
	"github.com/ar4mirez/lucy/internal/remote"
)

// Consumer is the event store consumer the exporter reads the log with.
const Consumer = "telemetry"

// KeepDays is how many days of trace files are kept.
const KeepDays = 7

// Exporter turns the event log into OTLP/JSON traces: a file per UTC day in Dir, each line one
// ExportTraceServiceRequest, and, when Collector is set, the same request POSTed to its
// /v1/traces. It reads the log as Consumer and acks each batch once its spans are in the file; a
// collector that does not answer is logged, and the file still holds the spans.
type Exporter struct {
	Store     *eventstore.Store
	Dir       string // traces/ in lucy's state directory: created 0700, files 0600
	Collector string // a loopback or tailnet ip:port; "" sends nothing
	Home      string // the user's home directory, which no prune may touch
	Version   string // lucy's version, the service.version resource attribute
	Log       *slog.Logger
	Now       func() time.Time
	Client    *http.Client // nil: one client, built on first use, with a 5 s timeout, no proxy and no redirects

	once sync.Once
}

// CheckCollector refuses a collector that is not a loopback or tailnet ip:port, as the remote
// transport's listen addresses are checked.
func CheckCollector(addr string) error {
	if addr == "" {
		return nil
	}
	if _, err := remote.Binds([]string{addr}); err != nil {
		return fmt.Errorf("telemetry: collector %s: %w", addr, err)
	}
	return nil
}

// Run exports until ctx ends, every interval.
func (x *Exporter) Run(ctx context.Context, interval time.Duration) error {
	if err := CheckCollector(x.Collector); err != nil {
		return err
	}
	lease, err := x.Store.Claim(ctx, Consumer)
	if err != nil {
		return err
	}
	for {
		if _, err := x.Step(ctx, &lease); err != nil && ctx.Err() == nil {
			x.log().Warn("telemetry: traces not exported", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// Step exports what the log holds past lease's cursor, in batches, and returns how many spans it
// wrote. Each step then prunes old trace files, whether or not there was anything to export.
func (x *Exporter) Step(ctx context.Context, lease *eventstore.Lease) (int, error) {
	n, err := x.export(ctx, lease)
	if err := x.prune(); err != nil {
		x.log().Warn("telemetry: old trace files kept", "err", err)
	}
	return n, err
}

func (x *Exporter) export(ctx context.Context, lease *eventstore.Lease) (int, error) {
	written := 0
	for {
		evs, err := x.Store.ReadAfter(ctx, lease.Cursor, 500)
		if err != nil || len(evs) == 0 {
			return written, err
		}
		var spans []Span
		for _, e := range evs {
			s, err := FromEvent(ctx, x.Store, e)
			if err != nil {
				return written, err
			}
			spans = append(spans, s...)
		}
		if len(spans) > 0 {
			body, err := Encode(spans, x.Version)
			if err != nil {
				return written, err
			}
			if err := x.write(body); err != nil {
				return written, err
			}
			x.send(ctx, body)
			written += len(spans)
		}
		last := evs[len(evs)-1].Seq
		if err := x.Store.Ack(ctx, Consumer, last, lease.Generation); err != nil {
			return written, err
		}
		lease.Cursor = last
	}
}

func (x *Exporter) now() time.Time {
	if x.Now != nil {
		return x.Now().UTC()
	}
	return time.Now().UTC()
}

func (x *Exporter) log() *slog.Logger {
	if x.Log != nil {
		return x.Log
	}
	return slog.Default()
}

// write appends body, one line, to today's file.
func (x *Exporter) write(body []byte) error {
	if err := os.MkdirAll(x.Dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(x.Dir, "traces-"+x.now().Format("2006-01-02")+".jsonl")
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- a day's file in lucy's own traces directory
	if err != nil {
		return err
	}
	if _, err := f.Write(append(body, '\n')); err != nil {
		_ = f.Close() // the write error is the one to report
		return err
	}
	return f.Close()
}

// send POSTs body to the collector, when there is one, and to no one else: no proxy from the
// environment, no redirect followed. A failure is logged only.
func (x *Exporter) send(ctx context.Context, body []byte) {
	if x.Collector == "" {
		return
	}
	c := x.client()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+x.Collector+"/v1/traces", bytes.NewReader(body))
	if err != nil {
		x.log().Warn("telemetry: the collector was not sent the traces", "err", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		x.log().Warn("telemetry: the collector was not sent the traces", "err", err)
		return
	}
	_ = resp.Body.Close() // nothing to read
	if resp.StatusCode/100 != 2 {
		x.log().Warn("telemetry: the collector refused the traces", "status", resp.Status)
	}
}

// client is Client, or else the one default client this exporter keeps for every batch.
func (x *Exporter) client() *http.Client {
	x.once.Do(func() {
		if x.Client == nil {
			x.Client = &http.Client{Timeout: 5 * time.Second,
				Transport:     &http.Transport{Proxy: nil, MaxIdleConns: 1, IdleConnTimeout: 90 * time.Second},
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		}
	})
	return x.Client
}

// prune removes trace files older than KeepDays, through the path guard with Dir as its root.
func (x *Exporter) prune() error {
	entries, err := os.ReadDir(x.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var days []string
	for _, e := range entries {
		if d, ok := strings.CutSuffix(strings.TrimPrefix(e.Name(), "traces-"), ".jsonl"); ok && e.Type().IsRegular() && len(d) == 10 {
			if _, err := time.Parse("2006-01-02", d); err == nil {
				days = append(days, e.Name())
			}
		}
	}
	sort.Strings(days)
	cutoff := "traces-" + x.now().AddDate(0, 0, -KeepDays).Format("2006-01-02") + ".jsonl"
	old := slices.DeleteFunc(days, func(n string) bool { return n > cutoff })
	if len(old) == 0 {
		return nil
	}
	home := x.Home
	if home == "" {
		if home, err = os.UserHomeDir(); err != nil {
			return err
		}
	}
	g, err := pathguard.New(home, pathguard.Root{Kind: pathguard.Scratch, Path: x.Dir})
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range old {
		errs = append(errs, g.RemoveAll(filepath.Join(g.Roots()[0].Path, n)))
	}
	return errors.Join(errs...)
}

// Encode is spans as one OTLP/JSON ExportTraceServiceRequest.
func Encode(spans []Span, version string) ([]byte, error) {
	type kv = map[string]any
	var out []kv
	for _, s := range spans {
		keys := make([]string, 0, len(s.Attrs))
		for k := range s.Attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var attrs []kv
		for _, k := range keys {
			attrs = append(attrs, kv{"key": k, "value": anyValue(s.Attrs[k])})
		}
		span := kv{"traceId": s.TraceID, "spanId": s.SpanID, "name": s.Name, "kind": 1,
			"startTimeUnixNano": strconv.FormatInt(s.Start.UnixNano(), 10), "endTimeUnixNano": strconv.FormatInt(s.End.UnixNano(), 10),
			"attributes": attrs, "status": kv{"code": statusCode(s.Failed)}}
		if s.ParentID != "" {
			span["parentSpanId"] = s.ParentID
		}
		out = append(out, span)
	}
	return json.Marshal(kv{"resourceSpans": []kv{{
		"resource":   kv{"attributes": []kv{{"key": "service.name", "value": anyValue("lucy")}, {"key": "service.version", "value": anyValue(version)}}},
		"scopeSpans": []kv{{"scope": kv{"name": "lucy", "version": version}, "spans": out}},
	}}})
}

// statusCode is OTLP's STATUS_CODE_OK (1) or STATUS_CODE_ERROR (2).
func statusCode(failed bool) int {
	if failed {
		return 2
	}
	return 1
}

func anyValue(v any) map[string]any {
	switch t := v.(type) {
	case bool:
		return map[string]any{"boolValue": t}
	case int64:
		return map[string]any{"intValue": strconv.FormatInt(t, 10)}
	default:
		return map[string]any{"stringValue": fmt.Sprint(t)}
	}
}
