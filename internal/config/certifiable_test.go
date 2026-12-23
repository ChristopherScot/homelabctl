package config

import "testing"

func TestCertifiableHasNoDomainAllowlist(t *testing.T) {
	for _, h := range []string{
		"argo.home.chrisscotmartin.com",
		"approve.chrisscotmartin.com",
		"example.org",
		"a.b.co.uk",
		"service.customer-domain.io",
		"myapp.home",
	} {
		if !Certifiable(h) {
			t.Errorf("Certifiable(%q) = false, want true - a real domain was refused", h)
		}
	}
}

func TestCertifiableRejectsWhatNoCAWillSign(t *testing.T) {
	for _, h := range []string{
		"go",
		"argo.lab",
		"svc.local",
		"db.internal",
		"x.test",
		"y.invalid",
		"z.localhost",
		"w.example",
	} {
		if Certifiable(h) {
			t.Errorf("Certifiable(%q) = true, but no CA will issue - cert-manager would retry forever", h)
		}
	}
}
