package service

import (
	"context"
	"iter"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/media"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

// picturesAtOnce bounds the pictures decoded at a time in the process: one can take over 1 GB.
const picturesAtOnce = 2

var pictureSlots = make(semaphore, picturesAtOnce)

// FileMedia is Media by package media.
func FileMedia(cfg *config.StaticConfig) Media {
	return Media{
		Classify:    func(contentType string, filename *string) Kind { return media.Classify(contentType, deref(filename)) },
		MediaTypeOf: func(kind Kind, filename *string) kb.MediaType { return media.MediaTypeOf(kind, deref(filename)) },
		Split: func(ctx context.Context, kind Kind, path string, filename *string, s kb.Settings) (Drafts, error) {
			return split(ctx, cfg, kind, media.Source{Path: path}, deref(filename), s)
		},
		PackLines: media.PackLines,
		Sentences: media.Sentences,
		JudgePicture: func(data []byte) ([]byte, error) {
			pictureSlots <- struct{}{}
			defer pictureSlots.give()
			return media.JudgePicture(data)
		},
		QueryPicture: func(data []byte, low, high int) ([]byte, error) {
			pictureSlots <- struct{}{}
			defer pictureSlots.give()
			return media.QueryPicture(data, low, high)
		},
	}
}

func split(ctx context.Context, cfg *config.StaticConfig, kind Kind, src media.Source, filename string, s kb.Settings) (Drafts, error) {
	switch kind {
	case media.KindPDF:
		next, stop := iter.Pull2(media.SplitPDF(ctx, src, media.PDFOptions{PagePixels: s.PDFPagePixels, MaxPages: s.MaxPDFPages, Bands: s.PDFBands}))
		return &pulledDrafts{next, stop}, nil
	case media.KindImage:
		if err := pictureSlots.take(ctx); err != nil {
			return nil, err
		}
		defer pictureSlots.give()
		drafts, err := media.SplitImage(src, cfg.KBMaxImageMegapixels)
		return listedDrafts(drafts), err
	case media.KindAudio, media.KindVideo:
		window := s.AudioWindowSeconds
		if kind == media.KindVideo {
			window = s.VideoWindowSeconds
		}
		next, stop := iter.Pull2(media.SplitAV(ctx, src.Path, kind, media.AVOptions{WindowSeconds: window, OverlapSeconds: s.MediaOverlapSeconds,
			MaxSeconds: s.MaxMediaSeconds, MaxVideoWorkSeconds: float64(cfg.KBMaxVideoWorkSeconds)}))
		return &pulledDrafts{next, stop}, nil
	}
	text, err := media.ReadText(ctx, src, filename)
	if err != nil {
		return nil, err
	}
	enc, err := tokenizer.Get(cfg.TokenizerEncoding)
	if err != nil {
		return nil, err
	}
	return listedDrafts(media.SplitText(enc, text, s.TextPassageTokens)), nil
}

type pulledDrafts struct {
	next func() (kb.Draft, error, bool)
	stop func()
}

func (d *pulledDrafts) Next(context.Context) (*kb.Draft, error) {
	draft, err, ok := d.next()
	if err != nil || !ok {
		return nil, err
	}
	return &draft, nil
}

func (d *pulledDrafts) Close() error {
	d.stop()
	return nil
}

func listedDrafts(drafts []kb.Draft) Drafts {
	next, stop := iter.Pull2(func(yield func(kb.Draft, error) bool) {
		for _, d := range drafts {
			if !yield(d, nil) {
				return
			}
		}
	})
	return &pulledDrafts{next, stop}
}
