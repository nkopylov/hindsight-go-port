package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/attachments"
	"github.com/nkopylov/hindsight-go-port/internal/audit"
	"github.com/nkopylov/hindsight-go-port/internal/banks"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/admission"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/ids"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/prompts/preview"
	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/retain/entry"
	"github.com/nkopylov/hindsight-go-port/internal/retain/pipeline"
	"github.com/nkopylov/hindsight-go-port/internal/retain/promptpreview"
	"github.com/nkopylov/hindsight-go-port/internal/retain/runtime"
	"github.com/nkopylov/hindsight-go-port/internal/store/pg"
)

func init() { registrars = append(registrars, (*Server).registerRetain) }

const retainPath = "/v1/default/banks/{bank_id}/memories"

const retainBatchEnabledRefusal = "Batch API is enabled (HINDSIGHT_API_RETAIN_BATCH_ENABLED=true) but async=false. " +
	"Batch operations can take several minutes to hours and will timeout in synchronous mode. " +
	"Please set async=true in your request to use background processing, or disable batch API " +
	"by setting HINDSIGHT_API_RETAIN_BATCH_ENABLED=false in your environment."

type retainer struct {
	s         *Server
	rt        *runtime.Runtime
	svc       *entry.Service
	admission *admission.Controller
}

func (s *Server) registerRetain() error {
	if s.banks == nil {
		return nil
	}
	e := s.d.Engine
	st := &e.Config.Static
	emb, err := s.embeddings()
	if err != nil {
		return err
	}
	rt, err := runtime.New(e, e.Clock, emb, s.llmTrace())
	if err != nil {
		return err
	}
	rt.Pipeline.Audit = s.audit
	svc, err := rt.Entry()
	if err != nil {
		return err
	}
	preview.Register("retain", promptpreview.Renderer(e.Clock))
	rr := &retainer{s: s, rt: rt, svc: svc, admission: admission.FromConfig(st)}
	s.retain = rr
	if err := rr.registerDryRun(); err != nil {
		return err
	}
	return s.Handle(http.MethodPost, retainPath, rr.retain)
}

// Banks is the server's bank service; nil without a database.
func (s *Server) Banks() *banks.Service { return s.banks }

// Audit is the server's audit log writer; nil without a database.
func (s *Server) Audit() *audit.Logger { return s.audit }

// RetainEntry is the server's retain entry; nil without a database.
func (s *Server) RetainEntry() *entry.Service {
	if s.retain == nil {
		return nil
	}
	return s.retain.svc
}

// strategyGroup is the items of one strategy; nil is no strategy, distinct from "".
type strategyGroup struct {
	strategy *string
	items    []pipeline.Item
}

func (rr *retainer) retain(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	m, ok := b.Model("request")
	if !ok {
		errmap.WriteEscaped(w, errors.New("binding: request is not a model"))
		return
	}
	release, err := rr.admission.Admit(r.Context(), admission.Retain, true)
	if err != nil {
		WriteError(w, err, retainPath)
		return
	}
	defer release()
	ctx := r.Context()
	rc := RequestContext(r)
	field := func(m *binding.Model, k string) any { v, _ := m.Fields.Get(k); return v }

	rawItems, _ := field(m, "items").([]any)
	items := make([]*binding.Model, len(rawItems))
	var revisited []string
	for i, it := range rawItems {
		items[i], _ = it.(*binding.Model)
		doc, _ := field(items[i], "document_id").(string)
		text, _ := field(items[i], "content").(string)
		if doc != "" && attachments.HasPlaceholderLike(text) && !slices.Contains(revisited, doc) {
			revisited = append(revisited, doc)
		}
	}
	carried := map[string][]pg.Attachment{}
	if len(revisited) > 0 {
		slices.Sort(revisited)
		if carried, err = rr.s.attachments().ForDocuments(ctx, rc, bankID, revisited); err != nil {
			rr.writeError(w, err)
			return
		}
	}
	contents := make([]attachments.Content, len(items))
	docs := make([]string, len(items))
	var arriving []attachments.DocumentAttachments
	for i, it := range items {
		docs[i], _ = field(it, "document_id").(string)
		allowed := map[string]bool{}
		for _, a := range carried[docs[i]] {
			allowed[a.ShortID] = true
		}
		limitPath := fmt.Sprintf("items[%d]", i)
		if contents[i], err = rr.s.canonicalContent(field(it, "content"), allowed, limitPath+".content", limitPath); err != nil {
			rr.writeError(w, err)
			return
		}
		if len(contents[i].Attachments) == 0 {
			continue
		}
		if docs[i] == "" {
			docs[i] = "retain_" + ids.Default.NewUUID().String()
		}
		at := slices.IndexFunc(arriving, func(d attachments.DocumentAttachments) bool { return d.DocumentID == docs[i] })
		if at < 0 {
			at = len(arriving)
			arriving = append(arriving, attachments.DocumentAttachments{DocumentID: docs[i]})
		}
		arriving[at].Attachments = append(arriving[at].Attachments, contents[i].Attachments...)
	}
	var groups []*strategyGroup
	for i, it := range items {
		var strategy *string
		if s, ok := field(it, "strategy").(string); ok {
			strategy = &s
		}
		var g *strategyGroup
		for _, cand := range groups {
			if (cand.strategy == nil) == (strategy == nil) && (strategy == nil || *cand.strategy == *strategy) {
				g = cand
			}
		}
		if g == nil {
			g = &strategyGroup{strategy: strategy}
			groups = append(groups, g)
		}
		doc := docs[i]
		c := pyjson.NewOrderedMap()
		c.Set("content", contents[i].Text)
		if names := attachmentNames(contents[i], carried[doc]); names.Len() > 0 {
			c.Set("attachment_filenames", names)
		}
		switch ts := field(it, "timestamp").(type) {
		case string:
			c.Set("event_date", nil)
		case binding.DateTime:
			c.Set("event_date", pyiso.Zoned{DateTime: *ts.Py})
		}
		if v, _ := field(it, "context").(string); v != "" {
			c.Set("context", v)
		}
		if v, _ := field(it, "metadata").(*pyjson.OrderedMap); v != nil && v.Len() > 0 {
			c.Set("metadata", v)
		}
		if doc != "" {
			c.Set("document_id", doc)
		}
		if ents, _ := field(it, "entities").([]any); len(ents) > 0 {
			out := make([]any, len(ents))
			for i, en := range ents {
				em, _ := en.(*binding.Model)
				typ, _ := field(em, "type").(string)
				if typ == "" {
					typ = "CONCEPT"
				}
				o := pyjson.NewOrderedMap()
				o.Set("text", field(em, "text"))
				o.Set("type", typ)
				out[i] = o
			}
			c.Set("entities", out)
			c.Set("resolve_entities", field(it, "resolve_entities"))
		}
		if tags, _ := field(it, "tags").([]any); len(tags) > 0 {
			c.Set("tags", tags)
		}
		if v := field(it, "observation_scopes"); v != nil {
			c.Set("observation_scopes", v)
		}
		if v := field(it, "update_mode"); v != nil {
			c.Set("update_mode", v)
		}
		if strategy != nil && *strategy != "" {
			c.Set("strategy", *strategy)
		}
		g.items = append(g.items, c)
	}

	var docTags []string
	if l, ok := field(m, "document_tags").([]any); ok {
		docTags = stringList(l)
	}
	// Before the attachments are stored, so that a refused retain leaves nothing behind. An operation validator is
	// asked first, so with one the retain itself checks and takes them back.
	for _, g := range groups {
		if rr.svc.Engine.Validator != nil {
			break
		}
		strategy := ""
		if g.strategy != nil {
			strategy = *g.strategy
		}
		if err := rr.svc.CheckWrites(ctx, rc, bankID, g.items, docTags, strategy); err != nil {
			rr.writeError(w, err)
			return
		}
	}
	var ingress map[string][]string
	if len(arriving) > 0 {
		if err = rr.rt.RequireVision(); err == nil {
			ingress, err = rr.s.attachments().Store(ctx, rc, bankID, arriving)
		}
		if err != nil {
			rr.writeError(w, err)
			return
		}
	}

	if async, _ := field(m, "async_").(bool); async {
		opID, _ := field(m, "operation_id").(string)
		if opID != "" && len(groups) != 1 {
			errmap.Write(w, errmap.New(http.StatusBadRequest, "operation_id requires all retain items to resolve to a single strategy"))
			return
		}
		var opIDs []string
		total := 0
		for _, g := range groups {
			res, err := rr.svc.SubmitAsyncRetain(ctx, entry.AsyncRequest{BankID: bankID, Items: g.items, RC: rc,
				DocumentTags: docTags, Strategy: g.strategy, OperationID: opID, Ingress: ingress})
			if err != nil {
				rr.writeError(w, err)
				return
			}
			opIDs = append(opIDs, res.OperationID)
			total += res.ItemsCount
		}
		resp := apiresp.RetainResponse{Success: true, BankID: bankID, ItemsCount: total, Async: true}
		if len(opIDs) > 0 {
			resp.OperationID = &opIDs[0]
		}
		if len(opIDs) > 1 {
			resp.OperationIDs = &opIDs
		}
		writeModel(w, resp)
		return
	}
	if rr.s.d.Engine.Config.Static.RetainBatchEnabled {
		errmap.Write(w, errmap.New(http.StatusBadRequest, retainBatchEnabledRefusal))
		return
	}
	total := 0
	var usage apiresp.TokenUsage
	started := clock.MonoNow()
	record := func(err error) {
		rr.s.d.Metrics.RecordOperation(ctx, metrics.Operation{Name: "retain", Source: "api", BankID: bankID,
			Duration: clock.Since(started), Outcome: operationOutcome(ctx, err)})
	}
	for _, g := range groups {
		strategy := ""
		if g.strategy != nil {
			strategy = *g.strategy
		}
		res, err := rr.svc.RetainBatchAsync(ctx, entry.Request{BankID: bankID, Items: g.items, RC: rc, DocumentTags: docTags,
			Strategy: strategy, OutboxFactory: rr.svc.RetainOutboxFactory(bankID, ""), Ingress: ingress})
		if err == nil && res.Cancelled {
			err = context.Canceled
		}
		if err != nil {
			record(err)
			if ctx.Err() != nil {
				slog.Info("[RETAIN CANCELLED] bank=" + bankID + " reason=client disconnected")
				errmap.Write(w, errmap.New(499, "client disconnected"))
				return
			}
			rr.writeError(w, err)
			return
		}
		total += len(g.items)
		usage.InputTokens += int(res.Usage.InputTokens)
		usage.OutputTokens += int(res.Usage.OutputTokens)
		usage.TotalTokens += int(res.Usage.TotalTokens)
		usage.CachedTokens += int(res.Usage.CachedTokens)
		usage.ThoughtsTokens += int(res.Usage.ThoughtsTokens)
	}
	record(nil)
	writeModel(w, apiresp.RetainResponse{Success: true, BankID: bankID, ItemsCount: total, Usage: &usage})
}

// attachmentNames are the file names of the content's attachments by short id: those the document
// already carries and the text still shows, then the ones that came with it.
func attachmentNames(content attachments.Content, carried []pg.Attachment) *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	shown := attachments.PlaceholderIDs(content.Text)
	for _, a := range carried {
		if a.Filename != nil && *a.Filename != "" && slices.Contains(shown, a.ShortID) {
			out.Set(a.ShortID, *a.Filename)
		}
	}
	for _, a := range content.Attachments {
		if a.Filename != nil && *a.Filename != "" {
			out.Set(a.ShortID(), *a.Filename)
		}
	}
	return out
}

// writeError maps a failed retain: 409 for an operation_id in use, 503 when embeddings are down,
// 400 for an invalid request or value, otherwise as any handler error.
func (rr *retainer) writeError(w http.ResponseWriter, err error) {
	var conflict *entry.RetainOperationConflictError
	var invalid *entry.InvalidRetainRequestError
	var unavailable *embeddings.UnavailableError
	var ve *engine.ErrValue
	var pe *pyval.Exception
	var blocked *pipeline.MemoryDefenseAllBlockedError
	var blind *runtime.VisionNotSupportedError
	switch {
	case errors.As(err, &blind):
		errmap.Write(w, errmap.New(http.StatusUnprocessableEntity, blind.Msg))
	case errors.As(err, &blocked):
		errmap.Write(w, errmap.New(http.StatusUnprocessableEntity, violations(blocked)))
	case errors.As(err, &conflict):
		errmap.Write(w, errmap.New(http.StatusConflict, conflict.Msg))
	case errors.As(err, &unavailable):
		errmap.Write(w, errmap.New(http.StatusServiceUnavailable, unavailable.Error(), [2]string{"Retry-After", "60"}))
	case errors.As(err, &invalid):
		errmap.Write(w, errmap.New(http.StatusBadRequest, invalid.Msg))
	case errors.As(err, &ve):
		errmap.Write(w, errmap.New(http.StatusBadRequest, ve.Msg))
	case errors.As(err, &pe) && pe.Class == "ValueError":
		errmap.Write(w, errmap.New(http.StatusBadRequest, pe.Msg))
	default:
		WriteError(w, err, "/v1/default/banks/{bank_id}/memories (retain)")
	}
}

// violations is the detail of a refused retain: the index, detector and message of each item.
func violations(e *pipeline.MemoryDefenseAllBlockedError) *pyjson.OrderedMap {
	list := make([]any, len(e.Violations))
	for i, v := range e.Violations {
		m := pyjson.NewOrderedMap()
		m.Set("index", int64(v.Index))
		m.Set("detector", v.Detector)
		m.Set("message", v.Message)
		list[i] = m
	}
	out := pyjson.NewOrderedMap()
	out.Set("violations", list)
	return out
}
