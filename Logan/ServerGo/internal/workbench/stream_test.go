package workbench

import (
	"bytes"
	"context"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

func parseRecords(ctx context.Context, raw []byte, format, rid, project string, max int) ([]Record, []Record, string) {
	var events []Record
	p := parseReader(ctx, bytes.NewReader(raw), format, rid, project, max, nil, func(ev Record) error { events = append(events, ev); return nil })
	if p.fatal != "" {
		events = nil
	}
	return events, p.bad, p.fatal
}
func TestStreamBounds(t *testing.T) {
	for _, raw := range []string{"[{}", "[{}] true", "[{},]", "{}"} {
		if _, _, fatal := parseRecords(t.Context(), []byte(raw), "json", "r", "p", 2); fatal != "INVALID_JSON_ARRAY" {
			t.Fatal(raw, fatal)
		}
	}
	p := parseReader(t.Context(), bytes.NewReader(bytes.Repeat([]byte("bad\n"), 999)), "jsonl", "r", "p", 1000, nil, nil)
	if p.errors != 999 || len(p.bad) != 100 {
		t.Fatal(p.errors, len(p.bad))
	}
}

// Compare live heap at the publication boundary on identical input.
// This excludes the input buffer, transaction batches and filesystem cache.
func BenchmarkEventRetention(b *testing.B) {
	raw := bytes.Repeat([]byte("{\"content\":\"synthetic sample\",\"level\":\"error\"}\n"), 10000)
	for _, mode := range []string{"retain", "stage"} {
		b.Run(mode, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				var events []Record
				emit := func(ev Record) error { events = append(events, ev); return nil }
				var stage *eventStage
				if mode == "stage" {
					var err error
					stage, err = newEventStage("p", 128<<20)
					if err != nil {
						b.Fatal(err)
					}
					emit = stage.add
				}
				result := parseReader(b.Context(), bytes.NewReader(raw), "jsonl", "r", "p", 10000, nil, emit)
				if result.count != 10000 {
					b.Fatal(result)
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				runtime.KeepAlive(events)
				runtime.KeepAlive(raw)
				if stage != nil {
					stage.file.Close()
				}
				b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc))/1024, "live-KiB")
			}
		})
	}
}

func TestReaderBoundaries(t *testing.T) {
	for _, sample := range []struct {
		raw, content string
		line         int
	}{
		{"\ufeff\n  中文", "  中文", 2},
		{"\n\n {\"content\":\"一\"}", "一", 3},
		{"\n [{\"content\":\"二\"}]", "二", 1},
	} {
		input := iotest.OneByteReader(strings.NewReader(sample.raw))
		result := parseReader(t.Context(), input, "auto", "r", "p", 10, nil, func(ev Record) error {
			if ev["line"] != sample.line || ev["content"] != sample.content {
				t.Fatal(ev)
			}
			return nil
		})
		if result.fatal != "" || result.count != 1 {
			t.Fatal(result)
		}
	}
	src := io.MultiReader(strings.NewReader("ok\n"), iotest.ErrReader(io.ErrUnexpectedEOF))
	p := parseReader(t.Context(), src, "text", "r", "p", 10, nil, func(Record) error { return nil })
	if p.fatal != "SOURCE_READ_FAILED" {
		t.Fatal(p)
	}
}
