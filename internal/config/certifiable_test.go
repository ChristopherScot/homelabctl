package config

import "testing"

func TestCertifiableHasNoDomainAllowlist(t *testing.T) {
	for _, h := range []string{
		"argo.home.chrisscotmartin.com", // LAN subdomain
		"approve.chrisscotmartin.com",   // no home label
		"example.org",
		"a.b.co.uk", // multi-label public suffix
		"service.customer-domain.io",
		"myapp.home", // .home passes the suffix check
	} {
		if !Certifiable(h) {
			t.Errorf("Certifiable(%q) = false, want true - a real domain was refused", h)
		}
	}
}

func TestCertifiableRejectsWhatNoCAWillSign(t *testing.T) {
	for _, h := range []string{
		"go",          // single label
		"argo.lab",    // local convention
		"svc.local",   // RFC 6762
		"db.internal", // ICANN private-use
		"x.test",      // RFC 6761
		"y.invalid",
		"z.localhost",
		"w.example",
	} {
		if Certifiable(h) {
			t.Errorf("Certifiable(%q) = true, but no CA will issue - cert-manager would retry forever", h)
		}
	}
}
