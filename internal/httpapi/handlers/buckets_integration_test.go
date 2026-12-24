//go:build integration

package handlers

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/azuretest"
	"github.com/nkopylov/hindsight-go-port/internal/filestore/s3test"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func TestFilesInGCSAndAzure(t *testing.T) {
	gcs, azure := s3test.New(t), azuretest.New(t)
	for name, b := range map[string]struct {
		environ []string
		objects map[string][]byte
		base    string
	}{
		"gcs":   {gcs.GCSEnviron(s3test.ServiceAccount(t)), gcs.Objects, gcs.URL + "/bucket/"},
		"azure": {azure.Environ(), azure.Objects, azure.URL + "/acct/bucket/"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, kv := range b.environ {
				k, v, _ := strings.Cut(kv, "=")
				t.Setenv(k, v) // the server reads the address of the fake from its own environment
			}
			r, s := newLexServer(t, b.environ...)
			bank := newBankID(name + " ü%")
			path := url.PathEscape(bank)
			r.exec("INSERT INTO "+fq.TableExplicit("banks", webhookTenant)+" (bank_id) VALUES ($1)", bank)
			for range 2 {
				if st, body := r.uploadFiles(path, `{}`, part{"notes.txt", "", "text"}); st != http.StatusOK {
					t.Fatalf("%d %v", st, body)
				}
			}
			if stored, err := r.convertFile(bank, b.environ...); err != nil || stored || len(b.objects) != 1 {
				t.Errorf("%v, the file is stored: %v, objects %d", err, stored, len(b.objects))
			}
			_, body := r.do("POST", "/v1/default/banks/"+path+"/transfer/export", nil)
			ops, id := fq.TableExplicit("async_operations", webhookTenant), body["operation_id"].(string)
			task, err := pyjson.LoadsString(r.text("SELECT task_payload::text FROM "+ops+" WHERE operation_id = $1", id))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Transfer().RunExportBank(fq.WithSchema(t.Context(), webhookTenant), task.(*pyjson.OrderedMap), id); err != nil {
				t.Fatal(err)
			}
			link := r.text("SELECT result_metadata->>'download_url' FROM "+ops+" WHERE operation_id = $1", id)
			key := r.text("SELECT result_metadata->>'storage_key' FROM "+ops+" WHERE operation_id = $1", id)
			if u, err := url.Parse(link); err != nil || !strings.HasPrefix(link, b.base) || !strings.HasSuffix(u.Path, "/bucket/"+key) || b.objects[key] == nil {
				t.Errorf("download_url %s of %s", link, key)
			}
			resp, archive := r.get("/v1/default/files/download/" + (&url.URL{Path: key}).EscapedPath())
			if resp.StatusCode != http.StatusOK || string(archive) != string(b.objects[key]) {
				t.Errorf("download: %d, %d bytes", resp.StatusCode, len(archive))
			}
			if st, body := r.do("DELETE", "/v1/default/banks/"+path, nil); st != http.StatusOK || len(b.objects) != 0 {
				t.Errorf("bank deleted: %d %v, %d objects left", st, body, len(b.objects))
			}
		})
	}
}
