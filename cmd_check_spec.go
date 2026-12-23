package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ChristopherScot/homelabctl/internal/config"
	"github.com/ChristopherScot/homelabctl/internal/runtime"
	"gopkg.in/yaml.v3"
)

// operation holds the OpenAPI fields that checkSpec inspects.
type operation struct {
	OperationID string                    `yaml:"operationId"`
	Summary     string                    `yaml:"summary"`
	Responses   map[string]map[string]any `yaml:"responses"`
}

// httpMethods identifies operations among path-level keys such as parameters
// and $ref.
var httpMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"options": true, "head": true, "patch": true, "trace": true,
}

// checkSpec reads openapi.yml when present unless the config disables it.
// Leave full OpenAPI validation to the generator.
func checkSpec(dir string, add func(string, ...any)) {
	c, configErr := config.Load(filepath.Join(dir, configName))
	if configErr == nil && !c.Spec {
		return
	}

	path := filepath.Join(dir, "openapi.yml")
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		add("reading %s: %v", path, err)
		return
	}

	var spec struct {
		Info specInfo `yaml:"info"`
		// Keep each value as a node until we know it represents an
		// operation. Path-level parameters form a list and cannot
		// decode into an operation.
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		add("%s is not valid YAML: %v", path, err)
		return
	}

	version, err := spec.Info.version()
	if err != nil {
		add("%v", err)
	}

	// Only run client and operation checks for runtimes that generate
	// clients. Keep checking standalone specs without a config.yaml.
	if configErr == nil {
		r, err := runtime.Get(c.Runtime)
		if err != nil {
			add("%v", err)
			return
		}
		if !r.GeneratesClients() {
			return
		}
	} else if !errors.Is(configErr, os.ErrNotExist) {
		add("checking spec: %v", configErr)
		return
	}
	if version != "" {
		checkClientVersion(dir, version, add)
	}

	seen := map[string]string{}
	for route, item := range spec.Paths {
		for method, node := range item {
			if !httpMethods[method] {
				continue
			}
			var op operation
			if err := node.Decode(&op); err != nil {
				add("%s %s: %v", strings.ToUpper(method), route, err)
				continue
			}
			where := fmt.Sprintf("%s %s", strings.ToUpper(method), route)

			// An explicit operationId keeps the generated method name
			// and metric label stable when a route moves.
			switch {
			case op.OperationID == "":
				add("%s: no operationId - the generated method name and its metric label will change if the path does", where)
			default:
				if prev, dup := seen[op.OperationID]; dup {
					add("%s: operationId %q is already used by %s - generation will collide", where, op.OperationID, prev)
				}
				seen[op.OperationID] = where
			}

			// A default response describes errors outside the named
			// status codes.
			if _, ok := op.Responses["default"]; !ok {
				add("%s: no `default` response - handler errors will render as an undocumented empty 500", where)
			}

			// The summary supplies documentation for the generated
			// method.
			if op.Summary == "" {
				add("%s: no summary - the generated interface method will have no documentation", where)
			}
		}
	}
}

// checkClientVersion uses regen's read-only comparison to report existing
// clients whose versions differ from info.version.
func checkClientVersion(dir, specVersion string, add func(string, ...any)) {
	stale, err := syncVersions(dir, specVersion, true)
	if err != nil {
		add("checking client versions: %v", err)
		return
	}
	for _, f := range stale {
		add("%s does not report version %q - run `homelabctl regen`; otherwise X-Client-Version lies and consumers install a version the API does not claim",
			f, specVersion)
	}
}
