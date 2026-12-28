package runtime

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChristopherScot/oapi-gen/codegen"
)

// ogen passes requests that it cannot decode to NewError. The starter spec has
// no request body, so add an operation with one, then generate and test the
// scaffold as its author would.
func TestScaffoldAnswersAMalformedBodyWith400(t *testing.T) {
	if testing.Short() {
		t.Skip("downloads the pinned generator and compiles a scaffold")
	}
	r, err := Get("go-service")
	if err != nil {
		t.Fatal(err)
	}
	p := testParams()
	p.SpecVersion = InitialSpecVersion

	dir := t.TempDir()
	for _, f := range r.Artifacts(p).Files {
		body := f.Body
		if f.Path == "openapi.yml" {
			body = strings.Replace(body, "\npaths:\n", "\npaths:\n"+createWidgetPath, 1)
			if body == f.Body {
				t.Fatal("the starter spec has no paths: line to add an operation to")
			}
		}
		writeFile(t, filepath.Join(dir, f.Path), body)
	}
	writeFile(t, filepath.Join(dir, "widgets.go"), createWidgetHandler(p.Module))
	writeFile(t, filepath.Join(dir, "bad_request_test.go"), malformedBodyTest)

	for _, argv := range [][]string{
		append(strings.Fields(p.OapiGenCommand()), "generate", "self", "./openapi.yml", "--out", "api"),
		{"go", "get", "github.com/ogen-go/ogen@" + codegen.OgenVersion},
		{"go", "mod", "tidy"},
		{"go", "test", "./..."},
	} {
		cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
		}
	}
}

const createWidgetPath = `  /widgets:
    post:
      operationId: createWidget
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [name]
              properties:
                name:
                  type: string
      responses:
        '204':
          description: Created.
        default:
          description: Unexpected error.
          content:
            application/json:
              schema:
                $ref: '#/components/schemas/Error'

`

func createWidgetHandler(module string) string {
	return `package main

import (
	"context"

	"` + module + `/api"
)

func (service) CreateWidget(context.Context, *api.CreateWidgetReq) error { return nil }
`
}

const malformedBodyTest = `package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMalformedBody(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/widgets", strings.NewReader("{"))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	newHandler(t).ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d; body %s", w.Code, http.StatusBadRequest, w.Body)
	}
	var e struct{ Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Message == "" {
		t.Errorf("body %s is not the spec's Error (%v)", w.Body, err)
	}
}
`
