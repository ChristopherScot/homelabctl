package main

import (
	"bytes"
	"strings"
	"testing"
)

// Exercise report with Application status data so the test needs no cluster.
func TestStatusReportsWhatArgoSays(t *testing.T) {
	for _, tc := range []struct {
		name    string
		app     argoApp
		wantErr bool
		want    []string
	}{
		{
			name: "healthy is quiet and succeeds",
			app: func() argoApp {
				var a argoApp
				a.Status.Sync.Status = "Synced"
				a.Status.Health.Status = "Healthy"
				return a
			}(),
			want: []string{"Synced / Healthy"},
		},
		{
			name: "a rejected manifest shows the API server's own message",
			app: func() argoApp {
				var a argoApp
				a.Status.Sync.Status = "OutOfSync"
				a.Status.Health.Status = "Degraded"
				a.Status.Conditions = append(a.Status.Conditions, struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				}{"SyncError", `Cluster.postgresql.cnpg.io "db" is invalid: spec.instances`})
				return a
			}(),
			wantErr: true,
			want:    []string{"SyncError", "spec.instances", "OutOfSync / Degraded"},
		},
		{
			name: "degraded without a condition still fails",
			app: func() argoApp {
				var a argoApp
				a.Status.Sync.Status = "Synced"
				a.Status.Health.Status = "Degraded"
				return a
			}(),
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			err := report(&buf, "svc", tc.app)
			if tc.wantErr && err == nil {
				t.Error("an unhealthy service reported success")
			}
			if !tc.wantErr && err != nil {
				t.Errorf("a healthy service reported: %v", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(buf.String(), w) {
					t.Errorf("output missing %q:\n%s", w, buf.String())
				}
			}
		})
	}
}

func TestShortRev(t *testing.T) {
	if got := shortRev(strings.Repeat("a", 40)); got != "aaaaaaa" {
		t.Errorf("sha not shortened: %q", got)
	}
	if got := shortRev("v1.2.3"); got != "v1.2.3" {
		t.Errorf("tag was mangled: %q", got)
	}
}

// A database can fail inside the same Argo CD Application as a healthy
// Deployment. Show the database name and its own health message.
func TestStatusNamesTheFailingResource(t *testing.T) {
	var a argoApp
	a.Status.Sync.Status = "OutOfSync"
	a.Status.Health.Status = "Degraded"
	a.Status.Resources = append(a.Status.Resources,
		struct {
			Kind   string `json:"kind"`
			Name   string `json:"name"`
			Status string `json:"status"`
			Health struct {
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"health"`
		}{Kind: "Deployment", Name: "svc", Status: "Synced"},
	)
	bad := a.Status.Resources[0]
	bad.Kind, bad.Name, bad.Status = "Cluster", "svc-db", "OutOfSync"
	bad.Health.Status = "Degraded"
	bad.Health.Message = "instance svc-db-1 is not ready"
	a.Status.Resources = append(a.Status.Resources, bad)

	var buf bytes.Buffer
	if err := report(&buf, "svc", a); err == nil {
		t.Error("a degraded service reported success")
	}
	out := buf.String()
	if !strings.Contains(out, "cluster/svc-db") {
		t.Errorf("the failing resource was not named:\n%s", out)
	}
	if !strings.Contains(out, "instance svc-db-1 is not ready") {
		t.Errorf("the resource's own message was dropped:\n%s", out)
	}
	if strings.Contains(out, "deployment/svc") {
		t.Errorf("a healthy resource was listed:\n%s", out)
	}
}
