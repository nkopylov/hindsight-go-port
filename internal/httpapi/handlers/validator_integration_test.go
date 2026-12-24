//go:build integration

package handlers

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// refusing refuses whatever it is asked with a status no route has of its own.
type refusing struct {
	plugin.AllowAll
	except string
}

func (r refusing) no(hook string) error {
	if hook == r.except {
		return nil
	}
	return &plugin.Rejection{Reason: "refused in " + hook, Status: 418}
}

func (r refusing) Precheck(context.Context, *plugin.PrecheckRequest) error     { return r.no("precheck") }
func (r refusing) ValidateRetain(context.Context, *plugin.RetainRequest) error { return r.no("retain") }
func (r refusing) ValidateRecall(context.Context, *plugin.RecallRequest) error { return r.no("recall") }
func (r refusing) ValidateReflect(context.Context, *plugin.ReflectRequest) error {
	return r.no("reflect")
}
func (r refusing) ValidateBankRead(_ context.Context, q *plugin.BankReadRequest) error {
	return r.no(string(q.Operation))
}
func (r refusing) ValidateBankWrite(_ context.Context, q *plugin.BankWriteRequest) error {
	return r.no(string(q.Operation))
}
func (r refusing) ValidateCreateBank(context.Context, plugin.Actor, string) error {
	return r.no("create")
}
func (r refusing) ValidateImport(context.Context, *plugin.ImportRequest) error { return r.no("import") }
func (r refusing) FilterBankList(context.Context, plugin.Actor, []string) ([]string, error) {
	return nil, r.no("bank list")
}
func (r refusing) ValidateMentalModelGet(context.Context, plugin.Actor, string, string) error {
	return r.no("model get")
}
func (r refusing) ValidateMentalModelRefresh(context.Context, plugin.Actor, string, string) error {
	return r.no("model refresh")
}
func (r refusing) ValidateMemoryUpdate(context.Context, *plugin.MemoryUpdateRequest) error {
	return r.no("memory update")
}
func (r refusing) ValidateKnowledgeBankRead(context.Context, *plugin.KnowledgeBankReadRequest) error {
	return r.no("knowledge read")
}
func (r refusing) ValidateKnowledgeBankWrite(context.Context, *plugin.KnowledgeBankWriteRequest) error {
	return r.no("knowledge write")
}
func (r refusing) ValidateCreateKnowledgeBank(context.Context, plugin.Actor, string) error {
	return r.no("knowledge create")
}
func (r refusing) FilterKnowledgeBankList(context.Context, plugin.Actor, []string) ([]string, error) {
	return nil, r.no("knowledge list")
}

// notAsked are the routes that answer without asking the validator. A route that is missing here must ask it.
var notAsked = []string{"openapi", "swagger_ui_html", "swagger_ui_redirect", "redoc_html", "health_endpoint", "readiness_endpoint",
	"liveness_endpoint", "version_endpoint", "metrics_endpoint", "api_get_bank_template_schema",
	"api_get_bank_profile", "api_update_bank_disposition", "api_add_bank_background", "api_regenerate_entity_observations", "api_export_documents_removed",
	// Off here.
	"api_bank_llm_health",
	// There is no knowledge bank to filter, and Hindsight does not ask then either.
	"list_banks",
	// The archive is read first, and the one here is broken.
	"api_bank_transfer_import"}

// askedLater are the routes that ask nothing but the precheck: the retain of a file asks once it is converted.
var askedLater = []string{"api_file_retain"}

func TestValidatorOnEveryRoute(t *testing.T) {
	r := newRouteStory(t)
	for _, except := range []string{"", "precheck"} {
		r.eng.Validator = refusing{except: except}
		for _, route := range httpapi.Routes {
			if except != "" && route.Precheck == "" {
				continue
			}
			path, contentType, body := r.request(route)
			code, out := r.do("admin", route.Methods[0], path, contentType, body)
			if asked := code == 418 && strings.Contains(out, "refused in"); asked == (slices.Contains(notAsked, route.Name) || except != "" && slices.Contains(askedLater, route.Name)) {
				t.Errorf("%s %s (%s) without %q: %d %.200s", route.Methods[0], path, route.Name, except, code, out)
			}
			if except == "" && route.Precheck != "" && !strings.Contains(out, "refused in precheck") {
				t.Errorf("%s: %.200s", route.Name, out)
			}
		}
	}
	r.eng.Validator = nil
}
