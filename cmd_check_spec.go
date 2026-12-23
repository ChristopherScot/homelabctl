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

type operation struct {
	OperationID string                    `yaml:"operationId"`
	Summary     string                    `yaml:"summary"`
	Responses   map[string]map[string]any `yaml:"responses"`
}

var httpMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"options": true, "head": true, "patch": true, "trace": true,
}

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
		// Path-level parameters are a list. Decode only HTTP methods as
		// operations.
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

	// Check standalone specs too. A runtime without generated clients needs
	// only the version check.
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

			switch {
			case op.OperationID == "":
				add("%s: no operationId - the generated method name and its metric label will change if the path does", where)
			default:
				if prev, dup := seen[op.OperationID]; dup {
					add("%s: operationId %q is already used by %s - generation will collide", where, op.OperationID, prev)
				}
				seen[op.OperationID] = where
			}

			if _, ok := op.Responses["default"]; !ok {
				add("%s: no `default` response - handler errors will render as an undocumented empty 500", where)
			}

			if op.Summary == "" {
				add("%s: no summary - the generated interface method will have no documentation", where)
			}
		}
	}
}

func checkClientVersion(dir, specVersion string, add func(string, ...any)) {
	stale, err := syncVersions(dir, specVersion, true)
	if err != nil {
		add("checking client versions: %v", err)
		return
	}
	for _, f := range stale {
		add("%s does not report version %q. Run `homelabctl regen` to sync client versions with the spec",
			f, specVersion)
	}
}
