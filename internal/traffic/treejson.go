package traffic

import (
	"errors"
	"math"
	"strconv"
	"time"
	"unicode/utf8"
)

// appendNodeJSON appends n exactly as encoding/json would marshal it. The
// traffic tree has one node per hostname, and building it by reflection was
// most of a refresh's cost; TestNodeJSONMatchesEncodingJSON pins the output.
func appendNodeJSON(b []byte, n *node) ([]byte, error) {
	b = append(b, `{"id":`...)
	b = appendJSONString(b, n.ID)
	if n.ParentID != "" {
		b = append(b, `,"parentId":`...)
		b = appendJSONString(b, n.ParentID)
	}
	b = append(b, `,"kind":`...)
	b = appendJSONString(b, n.Kind)
	b = append(b, `,"label":`...)
	b = appendJSONString(b, n.Label)
	b = append(b, `,"state":`...)
	b = appendJSONString(b, n.State)
	if n.Reason != "" {
		b = append(b, `,"reason":`...)
		b = appendJSONString(b, n.Reason)
	}
	if n.RetryAt != nil {
		var err error
		if b, err = appendJSONTime(append(b, `,"retryAt":`...), *n.RetryAt); err != nil {
			return b, err
		}
	}
	if n.UpdatedAt != nil {
		var err error
		if b, err = appendJSONTime(append(b, `,"updatedAt":`...), *n.UpdatedAt); err != nil {
			return b, err
		}
	}
	if n.Estimate {
		b = append(b, `,"estimate":true`...)
	}
	b = strconv.AppendUint(append(b, `,"requests":`...), n.Requests, 10)
	b = strconv.AppendUint(append(b, `,"bytes":`...), n.Bytes, 10)
	b = strconv.AppendUint(append(b, `,"clientErrors":`...), n.ClientErrors, 10)
	b = strconv.AppendUint(append(b, `,"serverErrors":`...), n.ServerErrors, 10)
	if n.CacheServed != nil {
		b = strconv.AppendUint(append(b, `,"cacheServed":`...), *n.CacheServed, 10)
	}
	b = strconv.AppendUint(append(b, `,"requestsPerMin":`...), n.RequestsPerMin, 10)
	var err error
	if b, err = appendJSONFloat(append(b, `,"mbps":`...), n.Mbps); err != nil {
		return b, err
	}
	if n.Partial {
		b = append(b, `,"partial":true`...)
	}
	return append(b, '}'), nil
}

func appendJSONTime(b []byte, t time.Time) ([]byte, error) {
	b = append(b, '"')
	b, err := t.AppendText(b)
	return append(b, '"'), err
}

var errJSONFloat = errors.New("traffic: unsupported float value")

// appendJSONFloat formats like encoding/json: plain decimals, with exponents
// only below 1e-6 or from 1e21, and no leading zero in the exponent.
func appendJSONFloat(b []byte, f float64) ([]byte, error) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return b, errJSONFloat
	}
	format := byte('f')
	if abs := math.Abs(f); abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	b = strconv.AppendFloat(b, f, format, -1, 64)
	if format == 'e' {
		if n := len(b); n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return b, nil
}

const hexDigits = "0123456789abcdef"

// plainJSON marks the ASCII bytes encoding/json copies into a string as is.
var plainJSON = func() (t [utf8.RuneSelf]bool) {
	for c := 0x20; c < utf8.RuneSelf; c++ {
		t[c] = c != '"' && c != '\\' && c != '<' && c != '>' && c != '&'
	}
	return t
}()

// appendJSONString quotes s like encoding/json: HTML-sensitive characters,
// U+2028 and U+2029 are escaped and invalid UTF-8 becomes U+FFFD.
func appendJSONString(b []byte, s string) []byte {
	b = append(b, '"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if plainJSON[c] {
				i++
				continue
			}
			b = append(b, s[start:i]...)
			switch c {
			case '"', '\\':
				b = append(b, '\\', c)
			case '\b':
				b = append(b, '\\', 'b')
			case '\f':
				b = append(b, '\\', 'f')
			case '\n':
				b = append(b, '\\', 'n')
			case '\r':
				b = append(b, '\\', 'r')
			case '\t':
				b = append(b, '\\', 't')
			default:
				b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b = append(b, s[start:i]...)
			b = append(b, "�"...)
		case r == ' ' || r == ' ':
			b = append(b, s[start:i]...)
			b = append(b, '\\', 'u', '2', '0', '2', hexDigits[r&0xf])
		default:
			i += size
			continue
		}
		i += size
		start = i
	}
	b = append(b, s[start:]...)
	return append(b, '"')
}
