package handlers

import (
	"errors"
	"math/big"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/apiresp"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/binding"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/operations"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func (s *Server) registerOperations() error {
	if s.ops == nil {
		return nil
	}
	const op = "/v1/default/banks/{bank_id}/operations/{operation_id}"
	for _, r := range []struct {
		method, path string
		h            func(http.ResponseWriter, *http.Request, *binding.Bound)
	}{
		{http.MethodGet, "/v1/default/banks/{bank_id}/operations", s.listOperations},
		{http.MethodGet, op, s.getOperation},
		{http.MethodDelete, op, s.cancelOperation},
		{http.MethodPost, op + "/retry", s.retryOperation},
		{http.MethodDelete, op + "/delete", s.deleteOperation},
	} {
		if err := s.Handle(r.method, r.path, r.h); err != nil {
			return err
		}
	}
	return nil
}

func bigValue(v any) *big.Int {
	switch x := v.(type) {
	case int64:
		return big.NewInt(x)
	case *big.Int:
		return x
	}
	return big.NewInt(0)
}

func ptrInt(p *int64) *int {
	if p == nil {
		return nil
	}
	n := int(*p)
	return &n
}

func progressResp(p *operations.Progress) *apiresp.OperationProgress {
	if p == nil {
		return nil
	}
	out := &apiresp.OperationProgress{Stage: p.Stage, At: p.At, Processed: ptrInt(p.Processed), Total: ptrInt(p.Total)}
	if p.Detail != nil {
		var d apiresp.Map[int]
		for k, v := range p.Detail.All() {
			d.Set(k, int(v.(int64)))
		}
		out.Detail = &d
	}
	return out
}

func detailsResp(d *operations.Details) *apiresp.RefreshMentalModelOperationDetails {
	if d == nil {
		return nil
	}
	return &apiresp.RefreshMentalModelOperationDetails{OperationType: "refresh_mental_model", Outcome: d.Outcome, FailureReason: d.FailureReason}
}

func objectPtr(m *pyjson.OrderedMap) *apiresp.Object {
	if m == nil {
		return nil
	}
	o := object(m)
	return &o
}

func operationsQuery(b *binding.Bound) operations.ListOptions {
	o := operations.ListOptions{Limit: 20, Offset: bigValue(b.Values["offset"])}
	o.Status, _ = b.Values["status"].(string)
	o.Type, _ = b.Values["type"].(string)
	if l, ok := b.Values["limit"].(int64); ok {
		o.Limit = l
	}
	o.ExcludeParents, _ = b.Values["exclude_parents"].(bool)
	return o
}

func (s *Server) listOperations(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	o := operationsQuery(b)
	total, ops, err := s.ops.List(r.Context(), RequestContext(r), bankID, o)
	if err != nil {
		WriteError(w, err, "/v1/default/banks/"+bankID+"/operations")
		return
	}
	writeModel(w, operationsList(bankID, o, total, ops))
}

func operationsList(bankID string, o operations.ListOptions, total int64, ops []operations.Operation) apiresp.OperationsListResponse {
	resp := apiresp.OperationsListResponse{BankID: bankID, Total: int(total), Limit: int(o.Limit), Offset: int(o.Offset.Int64()),
		Operations: make([]apiresp.OperationResponse, len(ops))}
	for i, x := range ops {
		id, typ, retries := x.ID, x.Type, int(x.RetryCount)
		resp.Operations[i] = apiresp.OperationResponse{
			ID: id, TaskType: typ, OperationID: &id, OperationType: &typ, ItemsCount: int(x.ItemsCount),
			DocumentID: x.DocumentID, Filename: x.Filename, MentalModelID: x.MentalModelID, Details: detailsResp(x.Details),
			CreatedAt: x.CreatedAt, UpdatedAt: x.UpdatedAt, StartedAt: x.StartedAt, CompletedAt: x.CompletedAt, Status: x.Status, ErrorMessage: x.ErrorMessage,
			RetryCount: &retries, NextRetryAt: x.NextRetryAt, Progress: progressResp(x.Progress),
		}
	}
	return resp
}

// operationID is the path's operation id, or false after answering 400 for one uuid.UUID refuses.
func operationID(w http.ResponseWriter, b *binding.Bound) (string, bool) {
	id, _ := b.Values["operation_id"].(string)
	if _, ok := operations.ParseUUID(id); !ok {
		errmap.Write(w, errmap.New(http.StatusBadRequest, "Invalid operation_id format: "+id))
		return "", false
	}
	return id, true
}

// writeOperationError answers an operation that is not in the bank 404, the rest as any route.
func writeOperationError(w http.ResponseWriter, err error, where string) {
	var nf *operations.NotFoundError
	if errors.As(err, &nf) {
		errmap.Write(w, errmap.New(http.StatusNotFound, nf.Msg))
		return
	}
	WriteError(w, err, where)
}

func (s *Server) getOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, ok := operationID(w, b)
	if !ok {
		return
	}
	include, _ := b.Values["include_payload"].(bool)
	st, err := s.ops.Get(r.Context(), RequestContext(r), bankID, id, include)
	if err != nil {
		WriteError(w, err, "GET /v1/default/banks/"+bankID+"/operations/"+id)
		return
	}
	writeModel(w, operationStatus(st))
}

func operationStatus(st *operations.Status) apiresp.OperationStatusResponse {
	resp := apiresp.OperationStatusResponse{OperationID: st.OperationID, Status: st.Status, ID: &st.OperationID}
	if st.Type != nil {
		resp.OperationType, resp.TaskType = st.Type, st.Type
		resp.MentalModelID = st.MentalModelID
		resp.CreatedAt, resp.UpdatedAt, resp.StartedAt, resp.CompletedAt = st.CreatedAt, st.UpdatedAt, st.StartedAt, st.CompletedAt
		resp.ErrorMessage, resp.RetryCount, resp.NextRetryAt = st.ErrorMessage, ptrInt(st.RetryCount), st.NextRetryAt
		resp.Progress, resp.Details = progressResp(st.Progress), detailsResp(st.Details)
		resp.ResultMetadata, resp.TaskPayload = objectPtr(st.ResultMetadata), objectPtr(st.TaskPayload)
		if st.IsParent {
			children := make([]apiresp.ChildOperationStatus, len(st.Children))
			for i, c := range st.Children {
				children[i] = apiresp.ChildOperationStatus{OperationID: c.OperationID, Status: c.Status,
					SubBatchIndex: ptrInt(c.SubBatchIndex), ItemsCount: ptrInt(c.ItemsCount), ErrorMessage: c.ErrorMessage}
			}
			resp.ChildOperations = &children
		}
	}
	return resp
}

func (s *Server) cancelOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, ok := operationID(w, b)
	if !ok {
		return
	}
	msg, err := s.ops.Cancel(r.Context(), RequestContext(r), bankID, id)
	if err != nil {
		writeOperationError(w, err, "/v1/default/banks/"+bankID+"/operations/"+id)
		return
	}
	writeModel(w, apiresp.CancelOperationResponse{Success: true, Message: msg, OperationID: id})
}

func (s *Server) retryOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, ok := operationID(w, b)
	if !ok {
		return
	}
	msg, err := s.ops.Retry(r.Context(), RequestContext(r), bankID, id)
	if err != nil {
		writeOperationError(w, err, "POST /v1/default/banks/"+bankID+"/operations/"+id+"/retry")
		return
	}
	writeModel(w, apiresp.RetryOperationResponse{Success: true, Message: msg, OperationID: id})
}

func (s *Server) deleteOperation(w http.ResponseWriter, r *http.Request, b *binding.Bound) {
	bankID, _ := b.Values["bank_id"].(string)
	id, ok := operationID(w, b)
	if !ok {
		return
	}
	msg, err := s.ops.Delete(r.Context(), RequestContext(r), bankID, id)
	if err != nil {
		writeOperationError(w, err, "DELETE /v1/default/banks/"+bankID+"/operations/"+id+"/delete")
		return
	}
	writeModel(w, apiresp.DeleteOperationResponse{Success: true, Message: msg, OperationID: id})
}
