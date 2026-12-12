package templateengines

import (
	"strings"
	"testing"

	"github.com/TacoContent/ironstate/internal/filters"
)

func TestRenderJinjaExprOutput(t *testing.T) {
	got, err := RenderJinja("Hello {{ name }}!", map[string]any{"name": "World"}, filters.New())
	if err != nil {
		t.Fatal(err)
	}
	if got != "Hello World!" {
		t.Fatalf("got %q", got)
	}
}

func TestRenderJinjaNestedFor(t *testing.T) {
	content := `{% for ent in enterprise %}{% for org in ent.orgs %}[{{ ent.host }}/{{ org }}]
{% endfor %}{% endfor %}`
	ctx := map[string]any{
		"enterprise": []any{
			map[string]any{"host": "github.example.com", "orgs": []any{"a", "b"}},
		},
	}
	got, err := RenderJinja(content, ctx, filters.New())
	if err != nil {
		t.Fatal(err)
	}
	want := "[github.example.com/a]\n[github.example.com/b]\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRenderJinjaIfElifElse(t *testing.T) {
	render := func(x float64) string {
		got, err := RenderJinja("{% if x > 1 %}big{% elif x == 1 %}one{% else %}small{% endif %}", map[string]any{"x": x}, filters.New())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if render(2) != "big" || render(1) != "one" || render(0) != "small" {
		t.Fatalf("if/elif/else branch selection incorrect: %q %q %q", render(2), render(1), render(0))
	}
}

func TestRenderJinjaSetIsScoped(t *testing.T) {
	// A 'set' inside a 'for' body is isolated to that iteration.
	content := `{% for i in items %}{% set doubled = i %}{{ doubled }}{% endfor %}|{{ doubled | default('unset') }}`
	got, err := RenderJinja(content, map[string]any{"items": []any{float64(1), float64(2)}}, filters.New())
	if err != nil {
		t.Fatal(err)
	}
	if got != "12|unset" {
		t.Fatalf("got %q", got)
	}
}

func TestRenderJinjaFilterPipeline(t *testing.T) {
	got, err := RenderJinja("{{ name | upper }}", map[string]any{"name": "abc"}, filters.New())
	if err != nil {
		t.Fatal(err)
	}
	if got != "ABC" {
		t.Fatalf("got %q", got)
	}
}

func TestRenderJinjaUnterminatedTagLeavesRestUntouched(t *testing.T) {
	got, err := RenderJinja("before {{ unterminated", map[string]any{}, filters.New())
	if err != nil {
		t.Fatal(err)
	}
	if got != "before {{ unterminated" {
		t.Fatalf("got %q", got)
	}
}

func TestRenderJinjaWhitespaceControlAndComments(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"tag left", "a \n{%- set x = 'b' %} {{ x }}", "a b"},
		{"tag right", "a{% set x = 'b' -%}\n  {{ x }}", "ab"},
		{"tag both", "a \n{%- if true -%}\n b \n{%- endif -%}\n c", "abc"},
		{"expression left", "a \n{{- 'b' }} c", "ab c"},
		{"expression right", "a {{ 'b' -}}\n c", "a bc"},
		{"expression both", "a \t{{- 'b' -}}\r\n c", "abc"},
		{"quoted closer", `a {{- "x-}}" -}} b`, "ax-}}b"},
		{"unary minus", "a {{ -1 }} b", "a -1 b"},
		{"comment", "a {# ' {{ invalid }} {% if #}\n b", "a \n b"},
		{"comment left", "a \n{#- ignored #} b", "a b"},
		{"comment right", "a {# ignored -#}\n b", "a b"},
		{"comment both", "a \n{#- ignored -#}\n b", "ab"},
		{"adjacent tags", "a {{ ' ' }}{%- set x = 'b' -%}{{ x }}", "a  b"},
		{"loop", "{% for x in items -%}\n {{- x -}} \n{% endfor %}", "12"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RenderJinja(tt.input, map[string]any{"items": []any{1, 2}}, filters.New())
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderJinjaUnterminatedComment(t *testing.T) {
	_, err := RenderJinja("before {# unterminated", nil, filters.New())
	if err == nil || !strings.Contains(err.Error(), "unterminated") {
		t.Fatalf("expected unterminated comment error, got %v", err)
	}
}

func TestRenderJinjaIterableLoop(t *testing.T) {
	const tpl = `{% if value is iterable %}{% for item in value %}[{{ item }}]{% endfor %}{% else %}scalar{% endif %}`
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"list", []any{"one", "two"}, "[one][two]"},
		{"typed slice", []string{"one", "two"}, "[one][two]"},
		{"array", [2]int{1, 2}, "[1][2]"},
		{"string", "aé", "[a][é]"},
		{"map keys", map[string]any{"b": 2, "a": 1}, "[a][b]"},
		{"empty", "", ""},
		{"nil", nil, "scalar"},
		{"number", 3, "scalar"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := RenderJinja(tpl, map[string]any{"value": tt.value}, filters.New())
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRenderJinjaTypeTests(t *testing.T) {
	const tpl = `{% if v is sequence %}S{% endif %}{% if v is mapping %}M{% endif %}{% if v is string %}T{% endif %}`
	for _, tt := range []struct {
		name  string
		value any
		want  string
	}{
		{"string", "text", "ST"},
		{"list", []any{}, "S"},
		{"map", map[string]any{}, "SM"},
		{"number", 1, ""},
		{"nil", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := map[string]any{"v": tt.value}
			got, err := RenderJinja(tpl, ctx, filters.New())
			if err != nil || got != tt.want {
				t.Fatalf("jinja got %q, err %v, want %q", got, err, tt.want)
			}
			source := writeJinja2Source(t, t.TempDir(), "types.j2", tpl)
			got, err = RenderJinja2(source, ctx, filters.New())
			if err != nil || got != tt.want {
				t.Fatalf("jinja2 got %q, err %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestRenderGoTemplateBasic(t *testing.T) {
	got, err := RenderGoTemplate("Hello {{ .Name }}!", map[string]any{"Name": "World"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "Hello World!" {
		t.Fatalf("got %q", got)
	}
}
