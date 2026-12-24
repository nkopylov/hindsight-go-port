package binding

import (
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyiso"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func init() {
	functions["hindsight_api.api.http.FileRetainRequest.reject_misplaced_file_metadata"] = misplacedFileMetadata
	functions["hindsight_api.api.http.FileRetainMetadata._reject_placeholder_timestamp"] = filePlaceholderTimestamp
}

// FileRetainRequest is the model of the "request" form field of a file upload.
const FileRetainRequest = "hindsight_api.api.http.FileRetainRequest"

// KnowledgeIngestFilesOptions is the same field of a knowledge bank's file upload.
const KnowledgeIngestFilesOptions = "hindsight_api.knowledge.routes.KnowledgeIngestFilesOptions"

var perFileFields = []string{"context", "document_id", "metadata", "strategy", "tags", "timestamp"}

func misplacedFileMetadata(_ *Function, in any) (any, []ErrorDetail) {
	m, ok := in.(*pyjson.OrderedMap)
	if !ok {
		return in, nil
	}
	set := func(name string) bool { v, _ := m.Get(name); return v != nil }
	var errs []string
	if misplaced := slices.DeleteFunc(slices.Clone(perFileFields), func(n string) bool { return !set(n) }); len(misplaced) > 0 {
		errs = append(errs, "Per-file fields ("+strings.Join(misplaced, ", ")+") must be placed in the corresponding 'files_metadata' entry")
	}
	if set("update_mode") {
		errs = append(errs, "'update_mode' is not supported by /files/retain, which always processes asynchronously")
	}
	if len(errs) > 0 {
		return nil, valueError(in, strings.Join(errs, "; "))
	}
	return in, nil
}

func filePlaceholderTimestamp(_ *Function, in any) (any, []ErrorDetail) {
	s, _ := in.(string)
	d, err := pyiso.FromISOFormat(strings.ReplaceAll(s, "Z", "+00:00"))
	if err == nil && pyiso.IsPlaceholderDate(d) {
		return nil, valueError(in, "timestamp year "+strconv.Itoa(d.Year)+" is a placeholder, not a date.")
	}
	return in, nil
}
