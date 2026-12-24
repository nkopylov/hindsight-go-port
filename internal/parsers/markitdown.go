package parsers

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/azureauth"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/markitdown"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
	"github.com/nkopylov/hindsight-go-port/internal/version"
)

const ocrDisabled = "Image OCR is not enabled for the markitdown parser. " +
	"Set HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_ENABLED=true and configure an OpenAI-compatible " +
	"OCR/vision endpoint with image-input support, or choose an OCR-capable parser."

// markitdownParser converts files in this process; only images need a model.
type markitdownParser struct{ ocr *ocr }

func newMarkitdown(s *config.StaticConfig) (*markitdownParser, error) {
	if !s.FileParserMarkitdownOcrEnabled {
		return &markitdownParser{}, nil
	}
	set := func(v *string) string {
		if v == nil {
			return ""
		}
		return pyfmt.Strip(*v)
	}
	model, base := set(s.FileParserMarkitdownOcrModel), set(s.FileParserMarkitdownOcrBaseURL)
	switch {
	case model == "":
		return nil, errors.New("Markitdown OCR is enabled but no model is configured. " + //nolint:staticcheck // the reference's text
			"Set HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_MODEL to an OpenAI-compatible OCR/vision model " +
			"with image-input support.")
	case s.FileParserMarkitdownOcrAPIKey == nil:
		return nil, errors.New("Markitdown OCR is enabled but no API key is configured. " + //nolint:staticcheck // the reference's text
			"Set HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_API_KEY.")
	case base == "":
		return nil, errors.New("Markitdown OCR is enabled but no base URL is configured. " + //nolint:staticcheck // the reference's text
			"Set HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_BASE_URL to an OpenAI-compatible OCR/vision endpoint.")
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_BASE_URL: %w", err)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/chat/completions"
	o := &ocr{url: u.String(), model: model, prompt: s.FileParserMarkitdownOcrPrompt,
		hc:      &http.Client{Transport: remote.Transport(ocrTimeout)},
		backoff: 500 * time.Millisecond,
		header: http.Header{"Authorization": {"Bearer " + *s.FileParserMarkitdownOcrAPIKey},
			"User-Agent": {"hindsight/openai-compatible/" + version.API}}}
	if raw := s.FileParserMarkitdownOcrDefaultHeaders; len(raw) > 0 {
		var h map[string]string
		if err := json.Unmarshal([]byte(raw), &h); err != nil {
			return nil, fmt.Errorf("HINDSIGHT_API_FILE_PARSER_MARKITDOWN_OCR_DEFAULT_HEADERS: %w", err)
		}
		for k, v := range h {
			o.header.Set(k, v)
		}
	}
	return &markitdownParser{ocr: o}, nil
}

func (p *markitdownParser) Name() string { return "markitdown" }

func (p *markitdownParser) Convert(ctx context.Context, data []byte, filename string) (string, error) {
	if p.ocr == nil && slices.Contains([]string{".jpg", ".jpeg", ".png"}, strings.ToLower(markitdown.Suffix(filename))) {
		return "", runtimeError("%s", ocrDisabled)
	}
	var o markitdown.Options
	if p.ocr != nil {
		o.Caption = p.ocr.read
	}
	text, err := markitdown.Convert(ctx, data, filename, o)
	if err == nil && text == "" {
		err = fmt.Errorf("No content extracted from '%s'", filename) //nolint:staticcheck // the reference's text
	}
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("Markitdown parsing failed for %s: %v", filename, err))
		return "", runtimeError("Failed to parse '%s': %v", filename, err)
	}
	return text, nil
}

const (
	ocrTimeout  = 600 * time.Second
	ocrAttempts = 3
)

// ocr reads images with an OpenAI-compatible vision model.
type ocr struct {
	url, model, prompt string
	header             http.Header
	hc                 *http.Client
	backoff            time.Duration
}

func (o *ocr) read(ctx context.Context, mime string, image []byte) (string, error) {
	type part map[string]any
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"model": o.model, "messages": []any{map[string]any{"role": "user", "content": []part{
		{"type": "text", "text": o.prompt},
		{"type": "image_url", "image_url": part{"url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(image)}},
	}}}}); err != nil {
		return "", err
	}
	header := o.header
	if header.Get("Authorization") == "Bearer "+azureauth.APIKey {
		token, err := azureauth.Key(ctx, azureauth.APIKey)
		if err != nil {
			return "", err
		}
		header = header.Clone()
		header.Set("Authorization", "Bearer "+token)
	}
	var data []byte
	var err error
	for attempt := range ocrAttempts {
		data, err = remote.Post(ctx, o.hc, o.url, header, body.Bytes(), ocrTimeout)
		if err == nil || !remote.IsTransient(err) || attempt == ocrAttempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(o.backoff << attempt):
		}
	}
	if err != nil {
		return "", err
	}
	var reply struct {
		Choices []struct{ Message struct{ Content string } }
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return "", fmt.Errorf("unreadable answer of the OCR model: %w", err)
	}
	if len(reply.Choices) == 0 {
		return "", errors.New("the OCR model answered without choices")
	}
	return reply.Choices[0].Message.Content, nil
}
