package core

import (
	"slices"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func TestApproveMobilePopulatesLighthouseDNSAndBlocklist(t *testing.T) {
	haveNebula(t)
	f, tmp, _ := newTestFleet(t)

	if err := f.SetTLS(tlsdns.Config{
		Domain:     "fleet.example.com",
		PrivateDNS: true,
	}); err != nil {
		t.Fatal(err)
	}

	_, laptopPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name:       "laptop",
		Pubkey:     laptopPub,
		Kind:       "mac",
		Group:      "admin",
		Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Revoke("laptop"); err != nil {
		t.Fatal(err)
	}
	bl, err := f.Registry.Blocklist()
	if err != nil || len(bl) != 1 {
		t.Fatalf("expected 1 blocklisted fingerprint, got %v err=%v", bl, err)
	}

	_, phonePub := makeKeypair(t, tmp, "phone")
	res, err := f.Approve(ApproveOpts{
		Name:       "phone",
		Pubkey:     phonePub,
		Kind:       "mobile",
		Group:      "admin",
		Passphrase: testPassphrase,
	})
	if err != nil {
		t.Fatalf("Approve mobile failed: %v", err)
	}
	if res.Lighthouse == nil {
		t.Fatal("expected Lighthouse info in mobile ApproveResult")
	}
	if res.Lighthouse.DNSDomain != "fleet.example.com" {
		t.Fatalf("expected DNSDomain=fleet.example.com, got %q", res.Lighthouse.DNSDomain)
	}
	if !slices.Equal(res.Lighthouse.Blocklist, bl) {
		t.Fatalf("expected Blocklist=%v, got %v", bl, res.Lighthouse.Blocklist)
	}
}

func TestMobileTemplate(t *testing.T) {
	haveNebula(t)
	f, tmp, _ := newTestFleet(t)

	if err := f.SetTLS(tlsdns.Config{
		Domain:     "fleet.example.com",
		PrivateDNS: true,
	}); err != nil {
		t.Fatal(err)
	}

	_, laptopPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name:       "laptop",
		Pubkey:     laptopPub,
		Kind:       "mac",
		Group:      "admin",
		Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Revoke("laptop"); err != nil {
		t.Fatal(err)
	}

	tpl, err := f.MobileTemplate("")
	if err != nil {
		t.Fatalf("MobileTemplate default failed: %v", err)
	}
	if tpl.Group != "admin" || tpl.CA == "" || tpl.CAID == "" || tpl.Lighthouse == nil {
		t.Fatalf("unexpected MobileTemplate result: %+v", tpl)
	}
	if strings.Contains(tpl.Config, "  key: |") || strings.Contains(tpl.Config, "  cert: |") {
		t.Fatalf("template config should be keyless and certless:\n%s", tpl.Config)
	}
	for _, want := range []string{
		"192.168.1.50:443",
		"home.example.com:443",
		"fleet.example.com",
		"blocklist:",
	} {
		if !strings.Contains(tpl.Config, want) {
			t.Fatalf("missing %q in template config:\n%s", want, tpl.Config)
		}
	}

	managedTpl, err := f.MobileTemplate("managed")
	if err != nil {
		t.Fatalf("MobileTemplate managed failed: %v", err)
	}
	if managedTpl.Group != "managed" || !strings.Contains(managedTpl.Config, "group: lighthouse") {
		t.Fatalf("expected managed outbound rules in template:\n%s", managedTpl.Config)
	}

	if _, err := f.MobileTemplate("bogus"); err == nil {
		t.Fatal("expected invalid group error")
	}
}
