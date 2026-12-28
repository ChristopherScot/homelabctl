package runtime

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChristopherScot/oapi-gen/codegen"
)

// ogen passes requests that it cannot decode to NewError, along with errors
// from handlers. The starter spec has no request body, so add an operation with
// one, then generate and test the scaffold as its author would.
func TestScaffoldErrorStatuses(t *testing.T) {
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
	writeFile(t, filepath.Join(dir, "error_status_test.go"), errorStatusTest(p.Module))

	for _, argv := range [][]string{
		append(strings.Fields(p.OapiGenCommand()), "generate", "self", "./openapi.yml", "--out", "api"),
		{"go", "get", "github.com/ogen-go/ogen@" + codegen.OgenVersion},
		{"go", "mod", "tidy"},
		{"go", "test", "./..."},
	} {
		runIn(t, dir, argv...)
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

var createWidget func(context.Context) error

func (service) CreateWidget(ctx context.Context, _ *api.CreateWidgetReq) error {
	return createWidget(ctx)
}
`
}

func errorStatusTest(module string) string {
	return `package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"` + module + `/api"
)

func TestErrorStatuses(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<h1>Starting</h1>")
	}))
	defer upstream.Close()

	for _, tc := range []struct {
		name, contentType, body string
		handler                 func(context.Context) error
		want                    int
	}{
		{name: "malformed body", contentType: "application/json", body: "{", want: http.StatusBadRequest},
		{name: "wrong content type", contentType: "text/plain", body: "x", want: http.StatusUnsupportedMediaType},
		{
			name: "handler error", contentType: "application/json", body: "{\"name\":\"x\"}",
			handler: func(context.Context) error { return errors.New("boom") },
			want:    http.StatusInternalServerError,
		},
		{
			name: "upstream sends HTML", contentType: "application/json", body: "{\"name\":\"x\"}",
			handler: func(ctx context.Context) error {
				c, err := api.New(upstream.URL, "svc")
				if err != nil {
					return err
				}
				_, err = c.GetRoot(ctx)
				return fmt.Errorf("upstream: %w", err)
			},
			want: http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			createWidget = tc.handler
			r := httptest.NewRequest(http.MethodPost, "/widgets", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			newHandler(t).ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Errorf("status = %d, want %d; body %s", w.Code, tc.want, w.Body)
			}
			var e struct{ Message string }
			if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Message == "" {
				t.Errorf("body %s is not the spec's Error (%v)", w.Body, err)
			}
		})
	}
}
`
}
