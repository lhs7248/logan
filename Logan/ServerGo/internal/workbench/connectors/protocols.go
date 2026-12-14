package connectors

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"logan/servergo/internal/protocol"
)

type ProtocolConfig struct {
	NativeKey, NativeIV, WebPrivateKey []byte
	EnableWeb                          bool
	MaxInputBytes, MaxPlainBytes       int64
	MaxLineBytes, MaxRecords           int
	TempDir                            string
}
type Protocols struct {
	config       ProtocolConfig
	native       *protocol.NativeDecoder
	web          *protocol.WebDecoder
	webEncrypted bool
}
type ProtocolEvent struct {
	Line    int    `json:"line"`
	Content string `json:"content"`
	LogType int    `json:"logType"`
	LogTime int64  `json:"logTime"`
}

func NewProtocols(c ProtocolConfig) (*Protocols, error) {
	if c.MaxInputBytes <= 0 || c.MaxInputBytes > 64<<20 {
		c.MaxInputBytes = 32 << 20
	}
	if c.MaxPlainBytes <= 0 || c.MaxPlainBytes > 128<<20 {
		c.MaxPlainBytes = 64 << 20
	}
	if c.MaxLineBytes <= 0 || c.MaxLineBytes > 4<<20 {
		c.MaxLineBytes = 1 << 20
	}
	if c.MaxRecords <= 0 || c.MaxRecords > 100000 {
		c.MaxRecords = 100000
	}
	p := &Protocols{config: c}
	if len(c.NativeKey) > 0 || len(c.NativeIV) > 0 {
		var err error
		p.native, err = protocol.NewNativeDecoder(c.NativeKey, c.NativeIV, protocol.Limits{MaxInput: c.MaxInputBytes, MaxFrame: c.MaxInputBytes})
		if err != nil {
			return nil, ErrInvalidRequest
		}
	}
	if len(c.WebPrivateKey) > 0 {
		der := c.WebPrivateKey
		if block, _ := pem.Decode(der); block != nil {
			der = block.Bytes
		}
		if key, err := x509.ParsePKCS8PrivateKey(der); err == nil {
			if _, ok := key.(*rsa.PrivateKey); !ok {
				return nil, ErrInvalidRequest
			}
		} else if _, err := x509.ParsePKCS1PrivateKey(der); err != nil {
			return nil, ErrInvalidRequest
		}
		p.webEncrypted = true
	}
	if c.EnableWeb || p.webEncrypted {
		p.web = protocol.NewWebDecoder(c.WebPrivateKey, c.MaxPlainBytes)
	}
	return p, nil
}
func (p *Protocols) NativeReady() bool       { return p != nil && p.native != nil }
func (p *Protocols) WebReady() bool          { return p != nil && p.web != nil }
func (p *Protocols) WebEncryptedReady() bool { return p != nil && p.webEncrypted }
func protocolError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, protocol.ErrLimit) || errors.Is(err, ErrLimitExceeded) {
		return ErrLimitExceeded
	}
	return ErrInvalidRequest
}
func (p *Protocols) Decode(ctx context.Context, format string, raw []byte) ([]ProtocolEvent, error) {
	events := []ProtocolEvent{}
	err := p.Stream(ctx, format, raw, func(e ProtocolEvent) error { events = append(events, e); return nil })
	if err != nil {
		return nil, err
	}
	return events, nil
}

// Stream emits provisional records. Callers must discard all output on error.
func (p *Protocols) Stream(ctx context.Context, format string, raw []byte, emit func(ProtocolEvent) error) error {
	return p.StreamReader(ctx, format, bytes.NewReader(raw), emit)
}

// StreamReader emits uncommitted records from a bounded protocol stream.
func (p *Protocols) StreamReader(ctx context.Context, format string, src io.Reader, emit func(ProtocolEvent) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch format {
	case "native":
		if !p.NativeReady() {
			return ErrUnconfigured
		}
	case "web":
		if !p.WebReady() {
			return ErrUnconfigured
		}
	default:
		return ErrInvalidRequest
	}
	limited := &io.LimitedReader{R: src, N: p.config.MaxInputBytes + 1}
	var err error
	if format == "native" {
		err = p.decodeNative(ctx, limited, emit)
	} else {
		err = p.decodeWeb(ctx, limited, emit)
	}
	if limited.N == 0 {
		return ErrLimitExceeded
	}
	return err
}
func (p *Protocols) decodeNative(ctx context.Context, src io.Reader, emit func(ProtocolEvent) error) error {
	plain, err := os.CreateTemp(p.config.TempDir, "logan-workbench-decode-*")
	if err != nil {
		return ErrUnavailable
	}
	defer os.Remove(plain.Name())
	defer plain.Close()
	// Backpressure keeps decrypted gzip bytes bounded. Join the producer even
	// when decompression rejects an early frame, before inspecting input state.
	compressed, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		decodeErr := p.native.DecodeStrict(ctx, src, writer)
		writer.CloseWithError(decodeErr)
		done <- decodeErr
	}()
	err = protocol.DecompressStrict(ctx, compressed, plain, p.config.MaxPlainBytes)
	compressed.Close()
	decodeErr := <-done
	if err != nil {
		return protocolError(ctx, err)
	}
	if decodeErr != nil {
		return protocolError(ctx, decodeErr)
	}
	if _, err = plain.Seek(0, 0); err != nil {
		return ErrUnavailable
	}

	reader := bufio.NewReader(plain)
	for {
		r, n, e := reader.ReadRune()
		if e == io.EOF {
			break
		}
		if e != nil {
			return ErrUnavailable
		}
		if r == utf8.RuneError && n == 1 {
			return ErrInvalidRequest
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if _, err = plain.Seek(0, 0); err != nil {
		return ErrUnavailable
	}
	line := 0
	var emitErr error
	err = protocol.ParseNativeRecords(ctx, plain, p.config.MaxLineBytes, p.config.MaxRecords, func(record protocol.NativeRecord) error {
		if record.Content == nil || !utf8.ValidString(*record.Content) {
			return ErrInvalidRequest
		}
		line++
		emitErr = emit(ProtocolEvent{Line: line, Content: *record.Content, LogType: record.LogType, LogTime: record.LogTime})
		return emitErr
	})
	if emitErr != nil {
		return emitErr
	}
	if err != nil {
		return protocolError(ctx, err)
	}
	if line == 0 {
		return ErrInvalidRequest
	}
	return nil
}
func strictBase64(s string) ([]byte, error) {
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return nil, ErrInvalidRequest
	}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding.Strict(), base64.RawStdEncoding.Strict(), base64.URLEncoding.Strict(), base64.RawURLEncoding.Strict()} {
		if b, err := encoding.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, ErrInvalidRequest
}
func (p *Protocols) decodeWeb(ctx context.Context, src io.Reader, emit func(ProtocolEvent) error) error {
	reader := bufio.NewReader(src)
	var prefix strings.Builder
	for {
		r, _, err := reader.ReadRune()
		if err != nil {
			return ErrInvalidRequest
		}
		if !unicode.IsSpace(r) {
			reader.UnreadRune()
			if r == '{' {
				var report struct {
					LogArray *string `json:"logArray"`
				}
				dec := json.NewDecoder(reader)
				if dec.Decode(&report) != nil || report.LogArray == nil {
					return ErrInvalidRequest
				}
				if _, err := dec.Token(); err != io.EOF {
					return ErrInvalidRequest
				}
				reader = bufio.NewReader(strings.NewReader(*report.LogArray))
			} else if prefix.Len() > 0 {
				reader = bufio.NewReader(io.MultiReader(strings.NewReader(prefix.String()), reader))
			}
			break
		}
		prefix.WriteRune(r)
	}
	line := 0
	total := int64(1)
	var size int64
	for more := true; more; {
		item, readErr := reader.ReadString(',')
		if readErr != nil && readErr != io.EOF {
			return ErrInvalidRequest
		}
		size += int64(len(item))
		more = readErr == nil
		if more {
			item = item[:len(item)-1]
		}
		line++
		if line > p.config.MaxRecords || size > p.config.MaxPlainBytes {
			return ErrLimitExceeded
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		decoded, err := url.QueryUnescape(item)
		if err != nil || !utf8.ValidString(decoded) {
			return ErrInvalidRequest
		}
		var envelope struct {
			V  int    `json:"v"`
			L  string `json:"l"`
			K  string `json:"k"`
			IV string `json:"iv"`
		}
		if json.Unmarshal([]byte(decoded), &envelope) != nil {
			return ErrInvalidRequest
		}
		payload, err := strictBase64(envelope.L)
		if err != nil {
			return err
		}
		switch envelope.V {
		case 0:
			if !utf8.Valid(payload) {
				return ErrInvalidRequest
			}
		case 1:
			if !p.webEncrypted {
				return ErrUnconfigured
			}
			if len(envelope.IV) != aes.BlockSize {
				return ErrInvalidRequest
			}
			if _, err := strictBase64(envelope.K); err != nil {
				return err
			}
		default:
			return ErrInvalidRequest
		}
		content, err := p.web.Parse(ctx, item)
		if err != nil {
			return protocolError(ctx, err)
		}
		total += int64(len(content) - 1)
		if total > p.config.MaxPlainBytes {
			return ErrLimitExceeded
		}
		var details []string
		if json.Unmarshal([]byte(content), &details) != nil || len(details) != 1 {
			return ErrInvalidRequest
		}
		for _, detail := range details {
			if len(detail) > p.config.MaxLineBytes {
				return ErrLimitExceeded
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal([]byte(detail), &fields) != nil || fields == nil {
				return ErrInvalidRequest
			}
			values := map[string]string{}
			for _, field := range []string{"t", "c", "d"} {
				v, ok := fields[field]
				if !ok || string(v) == "null" {
					return ErrInvalidRequest
				}
				var value string
				if json.Unmarshal(v, &value) != nil {
					value = string(v)
				}
				if value == "" {
					return ErrInvalidRequest
				}
				values[field] = value
			}
			if _, err := strconv.ParseInt(values["t"], 10, 32); err != nil {
				return ErrInvalidRequest
			}
			if _, err := strconv.ParseInt(values["d"], 10, 64); err != nil {
				return ErrInvalidRequest
			}
			if decoded, err := url.QueryUnescape(values["c"]); err != nil || !utf8.ValidString(decoded) {
				return ErrInvalidRequest
			}
		}
		parsed, err := p.web.ParseDetails(ctx, content, 0, time.UTC)
		if err != nil {
			return protocolError(ctx, err)
		}
		if len(parsed) != 1 {
			return ErrInvalidRequest
		}

		event := parsed[0]
		if err := emit(ProtocolEvent{Line: line, Content: event.Content, LogType: event.LogType, LogTime: event.LogTime}); err != nil {
			return err
		}
	}
	return nil
}
