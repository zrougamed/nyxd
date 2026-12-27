package logs

import (
	"encoding/json"
	"testing"
	"time"
)

func FuzzLineEncoder(f *testing.F) {
	for _, s := range []string{"", "plain", `"q" \ <a href="x">&</a>`, "\x00\x01\b\f\n\r\t\x1f\x7f", "é 日本 \u2028", "bad \xff\xfe utf8"} {
		f.Add(s, "web-1", int64(1798286633123456789))
	}
	f.Fuzz(func(t *testing.T, text, id string, ns int64) {
		now := time.Unix(0, ns).UTC()
		want, err := json.Marshal(Entry{Time: now, ContainerID: id, Stream: "stdout", Log: text})
		if err != nil {
			t.Skip()
		}
		got := newLineEncoder(id, "stdout").append(nil, now, []byte(text))
		if string(got) != string(want)+"\n" {
			t.Fatalf("got  %q\nwant %q", got, want)
		}
	})
}

func BenchmarkEncode(b *testing.B) {
	line := []byte(`10.88.0.1 - - [26/Dec/2026:17:49:26 +0000] "GET / HTTP/1.1" 200 896 "-" "-" "-"`)
	b.Run("json", func(b *testing.B) {
		for b.Loop() {
			_, _ = json.Marshal(Entry{Time: time.Now().UTC(), ContainerID: "web", Stream: "stdout", Log: string(line)})
		}
	})
	b.Run("append", func(b *testing.B) {
		e, buf := newLineEncoder("web", "stdout"), []byte(nil)
		for b.Loop() {
			buf = e.append(buf[:0], time.Now().UTC(), line)
		}
	})
}
