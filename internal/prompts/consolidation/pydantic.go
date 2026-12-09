package consolidation

// pydanticMessages is pydantic 2.14.4's message per error type the batch response model can
// raise, as tools/goldens/pydantic_errors.py captures them into
// testdata/errors/pydantic_consolidation.json. model_type is built per model title.
var pydanticMessages = map[string]string{
	"missing":     "Field required",
	"list_type":   "Input should be a valid list",
	"string_type": "Input should be a valid string",
}

func pydanticMessage(typ string) string {
	msg, ok := pydanticMessages[typ]
	if !ok {
		panic("consolidation: no pydantic message for error type " + typ)
	}
	return msg
}
