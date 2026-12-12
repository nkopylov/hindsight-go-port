package reflect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/jsonschema"
	reflectp "github.com/nkopylov/hindsight-go-port/internal/prompts/reflect"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
)

// StructuredOutput is the structured-output pass's result: Output, or Error saying why there is
// none, and the call's usage.
type StructuredOutput struct {
	Output *pyjson.OrderedMap
	Error  *string
	Usage  llm.TokenUsage
}

// excText is "<exception class>: <message>" of an error.
func excText(err error) string {
	var de *pyjson.DecodeError
	var pe *pyval.Exception
	var je *pyjson.Error
	var se *jsonschema.StructuredResponseError
	var re *reflectp.Error
	switch {
	case errors.As(err, &de):
		return "JSONDecodeError: " + de.Error()
	case errors.As(err, &pe):
		return pe.Class + ": " + pe.Msg
	case errors.As(err, &je), errors.As(err, &se), errors.As(err, &re):
		return err.Error()
	}
	return llm.PyClassOf(err) + ": " + err.Error()
}

func failedWith(reflectID string, err error) StructuredOutput {
	text := excText(err)
	slog.Warn(fmt.Sprintf("[REFLECT %s] Failed to generate structured output: %s", reflectID, err.Error()))
	return StructuredOutput{Error: &text}
}

// pyLen is len(v) for the values a JSON reply decodes to, or the TypeError it raises.
func pyLen(v any) (int, error) {
	switch x := v.(type) {
	case *pyjson.OrderedMap:
		return x.Len(), nil
	case []any:
		return len(x), nil
	case string:
		return len([]rune(x)), nil
	}
	return 0, &pyval.Exception{Class: "TypeError", Msg: "object of type '" + pyval.TypeName(v) + "' has no len()"}
}

// generateStructuredOutput extracts the caller's response schema from the answer with one
// structured call. Only a cancelled context is returned as an error; every other failure is the
// result's Error.
func generateStructuredOutput(ctx context.Context, provider *llm.Provider, answer string, schema *pyjson.OrderedMap,
	reflectID string, maxTokens *int, temperature *float64, strict bool) (StructuredOutput, error) {
	props, _ := schema.Get("properties")
	var format *jsonschema.Schema
	if pyval.Truthy(props) {
		f, err := jsonschema.StructuredResponse(schema)
		if err != nil {
			return failedWith(reflectID, err), nil
		}
		format = f
	}
	msgs, err := reflectp.StructuredOutputMessages(answer, schema)
	if errors.Is(err, reflectp.ErrNoStructuredProperties) {
		slog.Warn(fmt.Sprintf("[REFLECT %s] No fields found in response_schema, skipping structured output", reflectID))
		msg := err.Error()
		return StructuredOutput{Error: &msg}, nil
	}
	if err != nil {
		return failedWith(reflectID, err), nil
	}
	retries, initial, maxBackoff := 1, 0.25, 1.0
	r, err := provider.Call(ctx, llm.Request{Messages: msgs, ResponseFormat: format, Scope: "reflect_structured",
		StrictSchema: &strict, Temperature: temperature, MaxCompletionTokens: maxTokens, MaxRetries: &retries,
		InitialBackoff: &initial, MaxBackoff: &maxBackoff, SkipValidation: true})
	if err != nil {
		if cancelled(ctx, err) {
			return StructuredOutput{}, err
		}
		return failedWith(reflectID, err), nil
	}
	value := r.Content
	if _, ok := value.(*pyjson.OrderedMap); !ok {
		if value, err = pyjson.LoadsString(pyStr(value)); err != nil {
			return failedWith(reflectID, err), nil
		}
	}
	req, _ := schema.Get("required")
	required, _ := pyval.Iter(req)
	for _, f := range required {
		name, ok := f.(string)
		if !ok {
			continue
		}
		v, err := pyval.Get(value, name, nil)
		if err != nil {
			return failedWith(reflectID, err), nil
		}
		if l, isList := v.([]any); v == nil || v == "" || (isList && len(l) == 0) {
			slog.Warn(fmt.Sprintf("[REFLECT %s] Required field '%s' is empty in structured output", reflectID, name))
		}
	}
	n, err := pyLen(value)
	if err != nil {
		return failedWith(reflectID, err), nil
	}
	out, ok := value.(*pyjson.OrderedMap)
	if !ok {
		r := []rune(pyval.Repr(value))
		if len(r) > 50 {
			r = append(append(r[:25:25], []rune("...")...), r[len(r)-24:]...)
		}
		return failedWith(reflectID, &pyval.Exception{Class: "ValidationError",
			Msg: "1 validation error for StructuredOutputResult\nstructured_output\n  Input should be a valid dictionary " +
				"[type=dict_type, input_value=" + string(r) + ", input_type=" + pyval.TypeName(value) + "]\n" +
				"    For further information visit https://errors.pydantic.dev/2.14/v/dict_type"}), nil
	}
	slog.Info(fmt.Sprintf("[REFLECT %s] Generated structured output with %d fields", reflectID, n))
	u := r.Usage
	u.TotalTokens = u.InputTokens + u.OutputTokens
	return StructuredOutput{Output: out, Usage: u}, nil
}

// StructuredOutputFor is the structured-output pass of a mental-model refresh over its final
// content, run on provider with reflect's temperature and strict-schema settings.
func StructuredOutputFor(ctx context.Context, st *config.StaticConfig, provider *llm.Provider, content string,
	schema *pyjson.OrderedMap, id string, maxTokens *int) (StructuredOutput, error) {
	var temperature *float64
	if st.LLMTemperatureReflect != nil {
		zero := 0.0
		temperature = &zero
	}
	return generateStructuredOutput(ctx, provider, content, schema, id, maxTokens, temperature, st.LLMStrictSchemaReflect)
}
