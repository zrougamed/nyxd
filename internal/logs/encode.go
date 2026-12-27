package logs

import (
	"encoding/json"
	"time"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

// lineEncoder writes Entry values as json.Marshal does, byte for byte, without
// allocating for each line.
type lineEncoder struct {
	mid []byte // from the end of the time to the start of the log text
}

func newLineEncoder(containerID, stream string) lineEncoder {
	id, _ := json.Marshal(containerID)
	st, _ := json.Marshal(stream)
	mid := append([]byte(`","container_id":`), id...)
	mid = append(append(mid, `,"stream":`...), st...)
	return lineEncoder{mid: append(mid, `,"log":`...)}
}

// append adds one entry and its newline to dst. now must be in UTC.
func (e lineEncoder) append(dst []byte, now time.Time, text []byte) []byte {
	dst = append(dst, `{"time":"`...)
	dst = now.AppendFormat(dst, time.RFC3339Nano)
	dst = append(dst, e.mid...)
	dst = appendJSONString(dst, text)
	return append(dst, '}', '\n')
}

// appendJSONString appends s as a JSON string. Text outside ASCII goes through
// encoding/json, which also replaces invalid UTF-8.
func appendJSONString(dst, s []byte) []byte {
	from := len(dst)
	dst = append(dst, '"')
	start := 0
	for i, c := range s {
		if c >= utf8.RuneSelf {
			q, _ := json.Marshal(string(s))
			return append(dst[:from], q...)
		}
		if c >= ' ' && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
			continue
		}
		dst = append(dst, s[start:i]...)
		start = i + 1
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&15])
		}
	}
	return append(append(dst, s[start:]...), '"')
}
