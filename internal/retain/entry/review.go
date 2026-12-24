package entry

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// admit asks the operation validator about a retain, checks what the caller may write and returns the items as the
// validator left them. A refused retain takes back the attachments stored for it, which ingress names by document.
func (s *Service) admit(ctx context.Context, req Request, ingress map[string][]string) ([]pipeline.Item, error) {
	items, err := s.validate(ctx, req)
	if err == nil {
		err = s.CheckWrites(ctx, req.RC, req.BankID, items, req.DocumentTags, req.Strategy)
	}
	if err != nil {
		if derr := s.takeBack(ctx, req.BankID, req.Items, ingress); derr != nil {
			slog.WarnContext(ctx, fmt.Sprintf("The attachments of a refused retain in bank %s stay: %v", req.BankID, derr))
		}
		return nil, err
	}
	return items, nil
}

func (s *Service) validate(ctx context.Context, req Request) ([]pipeline.Item, error) {
	if s.Engine.Validator == nil {
		return req.Items, nil
	}
	files, err := s.attachmentsOf(ctx, req)
	if err != nil {
		return nil, err
	}
	sent := pluginItems(req.Items)
	r := &plugin.RetainRequest{By: engine.Actor(ctx, req.RC), Bank: req.BankID, Items: pluginItems(req.Items), Document: req.document(),
		FactTypeOverride: req.FactTypeOverride, Attachments: files}
	if err := s.Engine.Ask(ctx, "retain", func(v plugin.OperationValidator) error { return v.ValidateRetain(ctx, r) }); err != nil {
		return nil, err
	}
	if len(r.Items) != len(sent) {
		return nil, fmt.Errorf("ValidateRetain left %d of %d items", len(r.Items), len(sent))
	}
	out := make([]pipeline.Item, len(sent))
	for i, it := range req.Items {
		out[i] = changed(it, sent[i], r.Items[i])
	}
	return out, nil
}

// document is the one document of all items, "" when they have none or several.
func (r Request) document() string {
	if r.DocumentID != "" || len(r.Items) == 0 {
		return r.DocumentID
	}
	first, _ := get(r.Items[0], "document_id").(string)
	for _, it := range r.Items[1:] {
		if d, _ := get(it, "document_id").(string); d != first {
			return ""
		}
	}
	return first
}

func pluginItems(items []pipeline.Item) []plugin.RetainItem {
	out := make([]plugin.RetainItem, len(items))
	for i, it := range items {
		text := func(key string) string {
			v, _ := get(it, key).(string)
			return v
		}
		out[i] = plugin.RetainItem{Content: text("content"), Context: text("context"), Document: text("document_id"),
			Strategy: text("strategy"), Tags: stringsOf(get(it, "tags"))}
		if m, ok := get(it, "metadata").(*pyjson.OrderedMap); ok && m.Len() > 0 {
			out[i].Metadata = map[string]string{}
			for k, v := range m.All() {
				out[i].Metadata[k], _ = v.(string)
			}
		}
	}
	return out
}

// changed is it with what the validator changed, as a copy.
func changed(it pipeline.Item, before, after plugin.RetainItem) pipeline.Item {
	out := pyjson.NewOrderedMap()
	for k, v := range it.All() {
		out.Set(k, v)
	}
	for _, f := range []struct{ key, before, after string }{{"content", before.Content, after.Content}, {"context", before.Context, after.Context},
		{"document_id", before.Document, after.Document}, {"strategy", before.Strategy, after.Strategy}} {
		if f.before != f.after {
			out.Set(f.key, f.after)
		}
	}
	if !slices.Equal(before.Tags, after.Tags) {
		l := make([]any, len(after.Tags))
		for i, t := range after.Tags {
			l[i] = t
		}
		out.Set("tags", l)
	}
	if !maps.Equal(before.Metadata, after.Metadata) {
		m := pyjson.NewOrderedMap()
		for _, k := range slices.Sorted(maps.Keys(after.Metadata)) {
			m.Set(k, after.Metadata[k])
		}
		out.Set("metadata", m)
	}
	return out
}

func (s *Service) attachmentsOf(ctx context.Context, req Request) ([]plugin.Attachment, error) {
	var order []string
	names := map[string]string{}
	for _, it := range req.Items {
		text, _ := get(it, "content").(string)
		for _, id := range attachments.PlaceholderIDs(text) {
			if !slices.Contains(order, id) {
				order = append(order, id)
			}
		}
		if m, ok := get(it, "attachment_filenames").(*pyjson.OrderedMap); ok {
			for id, name := range m.All() {
				names[id], _ = name.(string)
			}
		}
	}
	stored, err := attachments.New(s.Engine, banks.New(s.Engine)).Resolve(engine.Authorized(ctx), req.RC, req.BankID, order)
	if err != nil {
		return nil, err
	}
	var out []plugin.Attachment
	for _, id := range order {
		if a, ok := stored[id]; ok {
			out = append(out, plugin.Attachment{ID: id, MediaType: a.MediaType, Kind: a.Kind, Filename: names[id], Bytes: a.ByteSize})
		}
	}
	return out, nil
}

// takeBack deletes the attachments that ingress stored for the documents of the refused items.
func (s *Service) takeBack(ctx context.Context, bankID string, items []pipeline.Item, ingress map[string][]string) error {
	if len(ingress) == 0 {
		return nil
	}
	c, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	var keys []string
	done := map[string]bool{}
	for _, it := range items {
		doc, _ := get(it, "document_id").(string)
		if len(ingress[doc]) == 0 || done[doc] {
			continue
		}
		done[doc] = true
		var gone []string
		if gone, err = pg.New(s.Engine.Names).DeleteAttachments(ctx, c.Conn, bankID, doc, ingress[doc]); err != nil {
			break
		}
		keys = append(keys, gone...)
	}
	c.Release()
	if err != nil {
		return err
	}
	return s.deleteUnnamedAttachments(ctx, bankID, keys)
}

// tell reports a finished retain, a fold as one retain for each operation in it: the first with all its tokens.
func (s *Service) tell(ctx context.Context, req Request, items []pipeline.Item, res Result) {
	if s.Engine.Validator == nil {
		return
	}
	all := plugin.RetainResult{By: engine.Actor(ctx, req.RC), Bank: req.BankID, Items: pluginItems(items), Document: req.document(),
		FactTypeOverride: req.FactTypeOverride, MemoryIDs: res.MemoryIDs, Source: plugin.FromRetain,
		InputTokens: int(res.Usage.InputTokens), OutputTokens: int(res.Usage.OutputTokens), TotalTokens: int(res.Usage.TotalTokens),
		CachedTokens: int(res.Usage.CachedTokens), ThoughtsTokens: int(res.Usage.ThoughtsTokens), ProcessedContentTokens: res.ProcessedContentTokens}
	parts := []plugin.RetainResult{all}
	if len(req.FoldMembers) > 1 {
		parts = parts[:0]
		at := 0
		for i, member := range req.FoldMembers {
			n := 0
			if i < len(req.FoldItems) {
				n = req.FoldItems[i]
			}
			p := all
			if i > 0 {
				p.InputTokens, p.OutputTokens, p.TotalTokens, p.CachedTokens, p.ThoughtsTokens, p.ProcessedContentTokens = 0, 0, 0, 0, 0, new(int)
			}
			p.Items = slice(all.Items, at, n)
			p.MemoryIDs = slice(all.MemoryIDs, at, n)
			p.FoldedWith = slices.DeleteFunc(slices.Clone(req.FoldMembers), func(id string) bool { return id == member })
			parts, at = append(parts, p), at+n
		}
	}
	for i := range parts {
		s.Engine.Tell(ctx, "retain", func(v plugin.OperationValidator) error { return v.OnRetainComplete(ctx, &parts[i]) })
	}
}

func slice[T any](l []T, from, n int) []T {
	from = min(from, len(l))
	return l[from:min(from+n, len(l))]
}
