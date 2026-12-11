package types

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"
)

func TestValidateToolArgs(t *testing.T) {
	schema := ParameterSchema{
		Type:     "object",
		Required: []string{"path", "limit"},
		Properties: map[string]PropertyDef{
			"path":    {Type: "string"},
			"limit":   {Type: "integer"},
			"ratio":   {Type: "number"},
			"force":   {Type: "boolean"},
			"tags":    {Type: "array"},
			"opts":    {Type: "object"},
			"comment": {Type: "string", Nullable: true},
			"note":    {Type: "string"},
		},
	}
	tests := []struct {
		name    string
		schema  ParameterSchema
		args    map[string]any
		wantErr string // substring; empty means valid
	}{
		{"valid decoded JSON", schema, map[string]any{"path": "a", "limit": float64(3), "ratio": 0.5, "force": true, "tags": []any{"x"}, "opts": map[string]any{}}, ""},
		{"valid json.Number", schema, map[string]any{"path": "a", "limit": json.Number("7")}, ""},
		{"valid Go native values", schema, map[string]any{"path": "a", "limit": 2, "tags": []string{"x"}}, ""},
		{"undeclared property accepted", schema, map[string]any{"path": "a", "limit": 1, "extra": 1}, ""},
		{"nullable accepts null", schema, map[string]any{"path": "a", "limit": 1, "comment": nil}, ""},
		{"optional null treated as absent", schema, map[string]any{"path": "a", "limit": 1, "note": nil}, ""},
		{"missing required", schema, map[string]any{"path": "a"}, `missing required property "limit"`},
		{"nil arguments", schema, nil, `missing required property "path"`},
		{"wrong type", schema, map[string]any{"path": 5, "limit": 1}, `property "path" must be string, got number`},
		{"fractional integer", schema, map[string]any{"path": "a", "limit": 1.5}, `property "limit" must be integer`},
		{"required null", schema, map[string]any{"path": nil, "limit": 1}, `property "path" must be string, got null`},
		{"all problems reported", schema, map[string]any{"force": "yes"}, `missing required property "path"; missing required property "limit"; property "force" must be boolean, got string`},
		{"empty schema accepts anything", ParameterSchema{}, map[string]any{"x": 1}, ""},
		{"untyped property accepts anything", ParameterSchema{Type: "object", Properties: map[string]PropertyDef{"x": {}}}, map[string]any{"x": []any{1}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateToolArgs(tt.schema, tt.args)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q", tt.wantErr)
			}
			if !errors.Is(err, ErrInvalidToolArguments) {
				t.Errorf("error %v does not match ErrInvalidToolArguments", err)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// A JSON string sent for an array or object property is decoded and checked
// as if it had been sent decoded. Everything else keeps today's refusal.
func TestCoerceToolArgs(t *testing.T) {
	schema := ParameterSchema{
		Type: "object",
		Properties: map[string]PropertyDef{
			"edits": {Type: "array", Items: &PropertyDef{Type: "object"}},
			"opts":  {Type: "object", Properties: map[string]PropertyDef{"tags": {Type: "array"}}},
			"maybe": {Type: "array", Nullable: true},
			"path":  {Type: "string"},
			"limit": {Type: "integer"},
			"ratio": {Type: "number"},
			"force": {Type: "boolean"},
			"any":   {},
		},
	}
	required := ParameterSchema{
		Type: "object", Required: []string{"edits"},
		Properties: map[string]PropertyDef{"edits": {Type: "array"}},
	}
	huge := `[` + strings.Repeat(`"x",`, maxCoercedArgBytes/4) + `"x"]`
	tests := []struct {
		name    string
		schema  ParameterSchema
		args    map[string]any
		want    map[string]any // the arguments returned; nil means args unchanged
		wantErr string         // substring; empty means valid
	}{
		{name: "real array", schema: schema, args: map[string]any{"edits": []any{map[string]any{"a": "b"}}}},
		{name: "real object", schema: schema, args: map[string]any{"opts": map[string]any{"tags": []any{"x"}}}},
		{name: "JSON string of an array", schema: schema,
			args: map[string]any{"edits": `[{"old":"a","new":"b"}]`},
			want: map[string]any{"edits": []any{map[string]any{"old": "a", "new": "b"}}}},
		{name: "JSON string of an array with surrounding space", schema: schema,
			args: map[string]any{"edits": " \n[1, 2]\t"},
			want: map[string]any{"edits": []any{json.Number("1"), json.Number("2")}}},
		{name: "JSON string keeps a large integer exact", schema: schema,
			args: map[string]any{"edits": `[9007199254740993]`},
			want: map[string]any{"edits": []any{json.Number("9007199254740993")}}},
		{name: "JSON string holding two values", schema: schema,
			args: map[string]any{"edits": `[1][2]`}, wantErr: `property "edits" must be array, got string`},
		{name: "JSON string holding an array then an object", schema: schema,
			args: map[string]any{"opts": `{"a":1} {}`}, wantErr: `property "opts" must be object, got string`},
		{name: "JSON string of an object", schema: schema,
			args: map[string]any{"opts": `{"tags":["x"]}`},
			want: map[string]any{"opts": map[string]any{"tags": []any{"x"}}}},
		{name: "JSON string of an empty array", schema: schema,
			args: map[string]any{"edits": `[]`},
			want: map[string]any{"edits": []any{}}},
		{name: "JSON string satisfies a required property", schema: required,
			args: map[string]any{"edits": `["a"]`},
			want: map[string]any{"edits": []any{"a"}}},
		{name: "other properties are kept", schema: schema,
			args: map[string]any{"edits": `[]`, "path": "a", "extra": "[1]"},
			want: map[string]any{"edits": []any{}, "path": "a", "extra": "[1]"}},
		{name: "JSON string of an object for an array", schema: schema,
			args: map[string]any{"edits": `{"a":1}`}, wantErr: `property "edits" must be array, got string`},
		{name: "JSON string of an array for an object", schema: schema,
			args: map[string]any{"opts": `[1]`}, wantErr: `property "opts" must be object, got string`},
		{name: "JSON string of a number for an array", schema: schema,
			args: map[string]any{"edits": `5`}, wantErr: `property "edits" must be array, got string`},
		{name: "JSON string of a string for an array", schema: schema,
			args: map[string]any{"edits": `"[1]"`}, wantErr: `property "edits" must be array, got string`},
		{name: "JSON null string for a nullable array", schema: schema,
			args: map[string]any{"maybe": `null`}, wantErr: `property "maybe" must be array, got string`},
		{name: "non-JSON string", schema: schema,
			args: map[string]any{"edits": `edit the file`}, wantErr: `property "edits" must be array, got string`},
		{name: "truncated JSON string", schema: schema,
			args: map[string]any{"edits": `[{"old":"a"`}, wantErr: `property "edits" must be array, got string`},
		{name: "JSON with trailing text", schema: schema,
			args: map[string]any{"edits": `[1] and more`}, wantErr: `property "edits" must be array, got string`},
		{name: "empty string", schema: schema,
			args: map[string]any{"edits": ``}, wantErr: `property "edits" must be array, got string`},
		{name: "oversize JSON string", schema: schema,
			args: map[string]any{"edits": huge}, wantErr: `property "edits" must be array, got string`},
		{name: "string property keeps a JSON-looking string", schema: schema,
			args: map[string]any{"path": `["a"]`}},
		{name: "untyped property keeps a JSON-looking string", schema: schema,
			args: map[string]any{"any": `["a"]`}},
		{name: "integer property is not decoded", schema: schema,
			args: map[string]any{"limit": "5"}, wantErr: `property "limit" must be integer, got string`},
		{name: "number property is not decoded", schema: schema,
			args: map[string]any{"ratio": "0.5"}, wantErr: `property "ratio" must be number, got string`},
		{name: "boolean property is not decoded", schema: schema,
			args: map[string]any{"force": "true"}, wantErr: `property "force" must be boolean, got string`},
		{name: "a decoded property does not hide another's error", schema: schema,
			args: map[string]any{"edits": `[]`, "path": 3},
			want: map[string]any{"edits": []any{}, "path": 3}, wantErr: `invalid tool arguments: property "path" must be string, got number`},
		{name: "undeclared property is not decoded", schema: schema,
			args: map[string]any{"extra": `[1]`}},
		{name: "nested string is left to the tool", schema: schema,
			args: map[string]any{"opts": map[string]any{"tags": `["x"]`}}},
		{name: "nested string inside a decoded object is left as sent", schema: schema,
			args: map[string]any{"opts": `{"tags":"[\"x\"]"}`},
			want: map[string]any{"opts": map[string]any{"tags": `["x"]`}}},
		{name: "a non-object schema is not decoded", schema: ParameterSchema{Type: "string"},
			args: map[string]any{"edits": `[1]`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := maps.Clone(tt.args)
			got, err := CoerceToolArgs(tt.schema, tt.args)
			if !reflect.DeepEqual(tt.args, before) {
				t.Fatalf("the caller's arguments changed: %v, want %v", tt.args, before)
			}
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got arguments %v", tt.wantErr, got)
				}
				if !errors.Is(err, ErrInvalidToolArguments) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %q, want ErrInvalidToolArguments containing %q", err, tt.wantErr)
				}
				if tt.want != nil {
					if !reflect.DeepEqual(got, tt.want) {
						t.Errorf("arguments = %#v, want %#v", got, tt.want)
					}
					return
				}
				// Nothing was decoded, so the refusal is today's.
				if today := ValidateToolArgs(tt.schema, tt.args); today == nil || err.Error() != today.Error() {
					t.Errorf("error = %q, want the text ValidateToolArgs reports today: %v", err, today)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := tt.want
			if want == nil {
				want = tt.args
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("arguments = %#v, want %#v", got, want)
			}
		})
	}
}

// ValidateToolArgs stays strict: it decodes nothing, so a caller that checks
// a value it will itself decode into types, such as a final answer, still
// refuses a string for an array.
func TestValidateToolArgsDoesNotDecode(t *testing.T) {
	schema := ParameterSchema{Type: "object", Properties: map[string]PropertyDef{"edits": {Type: "array"}}}
	if err := ValidateToolArgs(schema, map[string]any{"edits": `[1]`}); err == nil {
		t.Fatal("ValidateToolArgs accepted a string for an array property")
	}
}

// A value sent as a JSON string reaches the tool exactly as the same value
// sent decoded does once humagen reads it back from a record, numbers included.
func TestCoerceToolArgsMatchesARealValue(t *testing.T) {
	schema := ParameterSchema{Type: "object", Properties: map[string]PropertyDef{
		"ids":  {Type: "array"},
		"opts": {Type: "object"},
	}}
	const ids, opts = `[9007199254740993, 1.5, -0]`, `{"n":18446744073709551617,"list":[1e3]}`
	var real map[string]any
	dec := json.NewDecoder(strings.NewReader(`{"ids":` + ids + `,"opts":` + opts + `}`))
	dec.UseNumber()
	if err := dec.Decode(&real); err != nil {
		t.Fatal(err)
	}
	got, err := CoerceToolArgs(schema, map[string]any{"ids": ids, "opts": opts})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, real) {
		t.Fatalf("decoded string = %#v, want the real value %#v", got, real)
	}
}
