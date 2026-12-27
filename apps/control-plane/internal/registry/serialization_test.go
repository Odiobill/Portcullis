package registry

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Pause the first edit between its database write and the file deployment.
type pausedRepo struct {
	*fakeServiceRepo
	saved, resume chan struct{}
}

func (r *pausedRepo) Update(ctx context.Context, s Service) error {
	err := r.fakeServiceRepo.Update(ctx, s)
	if s.ProxyPort == 9001 {
		close(r.saved)
		<-r.resume
	}
	return err
}

func TestOverlappingEditsKeepRegistryAndFileTogether(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newLifecycleFixture(t, counterID())
		ctx := context.Background()
		initial, err := f.lc.Create(ctx, lcProxyService(""))
		if err != nil {
			t.Fatal(err)
		}
		repo := &pausedRepo{f.repo, make(chan struct{}), make(chan struct{})}
		f.lc.repo = repo
		a, b := initial, initial
		a.ProxyPort, b.ProxyPort = 9001, 9002
		done := make(chan error, 2)
		go func() { _, err := f.lc.Edit(ctx, a); done <- err }()
		<-repo.saved
		go func() { _, err := f.lc.Edit(ctx, b); done <- err }()
		synctest.Wait()
		close(repo.resume)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		stored := repo.services[initial.ID]
		output := readFile(t, filepath.Join(f.genDir, initial.ID+".caddy"))
		if stored.ProxyPort != 9002 || !strings.Contains(output, "reverse_proxy app_container:9002\n") {
			t.Errorf("both edits succeeded, registry port=%d, generated output=%s", stored.ProxyPort, output)
		}
	})
}

type cancelOnValidate struct{ cancel context.CancelFunc }

func (op cancelOnValidate) Validate() error { op.cancel(); return errValidate }
func (op cancelOnValidate) Reload() error   { return nil }

func TestDeployFailureCompensatesEvenAfterDisconnect(t *testing.T) {
	f := newLifecycleFixture(t, counterID())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.store.op = cancelOnValidate{cancel}
	_, err := f.lc.Create(ctx, lcProxyService(""))
	if err == nil || f.repo.deleteCtxErr != nil {
		t.Fatalf("cleanup used canceled request: %v, %v", err, f.repo.deleteCtxErr)
	}
}

type slowRecovery struct{ reloads int }

func (op *slowRecovery) Validate() error { return nil }
func (op *slowRecovery) Reload() error {
	op.reloads++
	if op.reloads == 2 {
		time.Sleep(11 * time.Second)
	}
	return nil
}

func TestSlowCaddyRecoveryLeavesTimeForRegistryCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newProvisionFixture(t)
		f.lc.store.op = &slowRecovery{}
		f.prov.err = errors.New("provisioning failed")
		_, _, err := f.lc.CreateProvisioned(t.Context(), lcProxyService(""))
		if !errors.Is(err, f.prov.err) || f.repo.deleteCtxErr != nil {
			t.Fatalf("registry cleanup lost time to Caddy: %v, %v", err, f.repo.deleteCtxErr)
		}
	})
}

// A CLI read after a lost connection must not report a registry edit that
// Caddy has not accepted and the control plane is about to roll back.
func TestReadsWaitForDeploymentAndCompensation(t *testing.T) {
	for _, read := range []string{"list", "get", "domain"} {
		t.Run(read, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newLifecycleFixture(t, counterID())
				ctx := t.Context()
				service, err := f.lc.Create(ctx, lcProxyService(""))
				if err != nil {
					t.Fatal(err)
				}
				repo := &pausedRepo{f.repo, make(chan struct{}), make(chan struct{})}
				f.lc.repo = repo
				f.op.validateOnce = true
				f.op.validateErr = errValidate
				edited := service
				edited.ProxyPort = 9001
				done := make(chan error, 1)
				go func() { _, err := f.lc.Edit(ctx, edited); done <- err }()
				<-repo.saved
				result := make(chan Service, 1)
				go func() {
					var got Service
					var err error
					switch read {
					case "list":
						var services []Service
						services, err = f.lc.List(ctx)
						if len(services) == 1 {
							got = services[0]
						}
					case "get":
						got, err = f.lc.Get(ctx, service.ID)
					case "domain":
						got, err = f.lc.Resolve(ctx, "app.example.com")
					}
					if err != nil {
						t.Error(err)
					}
					result <- got
				}()
				synctest.Wait()
				close(repo.resume)
				if err := <-done; !errors.Is(err, errValidate) {
					t.Fatal(err)
				}
				if got := <-result; got.ProxyPort != 3000 {
					t.Errorf("read uncommitted port %d", got.ProxyPort)
				}
			})
		})
	}
}
