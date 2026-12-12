package binding

import "fmt"

// BodyField validates in as Model.model_validate (python mode, lax) of the type of one field of a
// route's body model: the route is the one whose path is path, and the field's default and
// nullable wrappers are skipped. A model comes back as a *Model; a refusal is a *ValidationError
// whose locations are inside the field's type.
func BodyField(path, field string, in any) (any, error) {
	loadOnce.Do(load)
	if loadErr != nil {
		return nil, loadErr
	}
	s, err := bodyFieldSchema(path, field)
	if err != nil {
		return nil, err
	}
	out, errs := (&validator{}).validate(s, in)
	if len(errs) > 0 {
		return nil, &ValidationError{Errors: errs}
	}
	return out, nil
}

func bodyFieldSchema(path, field string) (*Schema, error) {
	for _, r := range spec.Routes {
		if r.Path != path || r.Dependant == nil {
			continue
		}
		for _, b := range r.Dependant.Body {
			if f := modelField(b.Schema, field); f != nil {
				s := f.Schema
				for s != nil && (s.Type == "default" || s.Type == "nullable") {
					s = s.Schema
				}
				return s, nil
			}
		}
	}
	return nil, fmt.Errorf("binding: no body field %q on %s", field, path)
}

func modelField(s *Schema, name string) *Field {
	if s == nil {
		return nil
	}
	if s.Type == "model-fields" {
		for _, f := range s.Fields {
			if f.Name == name {
				return f
			}
		}
		return nil
	}
	if s.Type == "definition-ref" {
		return modelField(definition(s.SchemaRef), name)
	}
	return modelField(s.Schema, name)
}
