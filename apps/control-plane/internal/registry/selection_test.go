package registry

import (
	"context"
	"errors"
	"testing"
)

func TestSelectedEditAndDelete(t *testing.T) {
	f := newLifecycleFixture(t, counterID())
	ctx := t.Context()
	s := lcProxyService("svc-first")
	s.Domains = append(s.Domains, "alias.example.com")
	s.DBName = "project"
	f.repo.Create(ctx, s)
	patch := func(v *Service) error {
		if len(f.lc.mutations) != 1 {
			t.Fatal("unlocked edit")
		}
		v.ProxyPort = 8080
		v.ID = "changed"
		v.DBName = ""
		v.Domains[0] = "changed.example.com"
		return nil
	}
	for _, dry := range []bool{true, false} {
		got, err := f.lc.EditSelected(ctx, "ALIAS.EXAMPLE.COM.", dry, patch)
		if err != nil || got.ProxyPort != 8080 || got.ID != s.ID || got.DBName != s.DBName {
			t.Fatalf("edit: %+v %v", got, err)
		}
		if dry && (f.repo.services[s.ID].Domains[0] != "App.Example.com" || f.repo.updateCalls != 0 || len(f.op.calls) != 0) {
			t.Fatal("preview mutated service")
		}
		if _, err = f.lc.DeleteSelected(ctx, s.ID, dry); !errors.Is(err, ErrProvisionedService) {
			t.Fatalf("delete: %v", err)
		}
	}
	if f.repo.updateCalls != 1 || len(f.op.calls) != 2 {
		t.Fatal("expected one deployment")
	}
	s.ID = "svc-second"
	f.repo.Create(ctx, s)
	if _, err := f.lc.DeleteSelected(ctx, "alias.example.com", false); !errors.Is(err, ErrAmbiguous) {
		t.Fatal(err)
	}
	if _, err := f.lc.Resolve(ctx, "missing.example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	if err := f.lc.ValidateCaddy(ctx2); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := f.lc.ValidateCaddy(ctx); err != nil || len(f.op.calls) != 3 || f.op.calls[2] != "validate" {
		t.Fatal(err, f.op.calls)
	}
}
func TestPreviewCreate(t *testing.T) {
	f := newLifecycleFixture(t, func() string { t.Fatal("generated ID"); return "" })
	s := lcProxyService("")
	if _, err := f.lc.PreviewCreate(s, true); err == nil {
		t.Fatal("missing provisioner")
	}
	got, err := f.lc.PreviewCreate(s, false)
	if err != nil || got.Domains[0] != "app.example.com" || len(f.repo.calls)+len(f.op.calls) != 0 {
		t.Fatal(got, err)
	}
	s.ProxyPort = 2019
	if _, err := f.lc.PreviewCreate(s, false); err == nil {
		t.Fatal("invalid port")
	}
}
