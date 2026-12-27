package registry

import (
	"context"
	"errors"
	"slices"
	"strings"
)

var ErrAmbiguous = errors.New("multiple services match this domain, use a service ID")

// Resolve accepts an opaque ID or an exact domain, including aliases.
// A wildcard domain matches only its literal registry label.
func (l *Lifecycle) Resolve(ctx context.Context, selector string) (Service, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, err
	}
	defer l.unlock()
	return l.resolveLocked(ctx, selector)
}

func (l *Lifecycle) resolveLocked(ctx context.Context, selector string) (Service, error) {
	if !strings.Contains(selector, ".") {
		return l.getLocked(ctx, selector)
	}
	domain := NormalizeDomain(selector)
	services, err := l.repo.List(ctx)
	if err != nil {
		return Service{}, err
	}
	var match Service
	for _, s := range services {
		if slices.ContainsFunc(s.Domains, func(d string) bool { return NormalizeDomain(d) == domain }) {
			if match.ID != "" {
				return Service{}, ErrAmbiguous
			}
			match = s
		}
	}
	if match.ID == "" {
		return Service{}, ErrNotFound
	}
	return match, nil
}

// PreviewCreate uses a placeholder only for validation and site rendering.
func (l *Lifecycle) PreviewCreate(s Service, provisionDB bool) (Service, error) {
	if provisionDB && l.Provisioner == nil {
		return Service{}, errors.New("database provisioning is unavailable")
	}
	s.ID = "preview"
	return prepare(s)
}

// EditSelected keeps resolution and patching inside the same critical
// section as deployment so partial edits preserve intervening changes.
func (l *Lifecycle) EditSelected(ctx context.Context, selector string, preview bool, patch func(*Service) error) (Service, error) {
	if err := l.lock(ctx); err != nil {
		return Service{}, err
	}
	defer l.unlock()
	prior, err := l.resolveLocked(ctx, selector)
	if err != nil {
		return Service{}, err
	}
	next := prior
	next.Domains = slices.Clone(prior.Domains)
	if err := patch(&next); err != nil {
		return Service{}, err
	}
	next.ID, next.DBName, next.DBUser = prior.ID, prior.DBName, prior.DBUser
	next, err = prepare(next)
	if err != nil {
		return Service{}, errors.Join(ErrInvalidService, err)
	}
	if preview {
		return next, nil
	}
	return l.edit(ctx, prior, next)
}

var ErrInvalidService = errors.New("invalid service configuration")

// ValidateCaddy checks the current configuration without reloading it.
func (l *Lifecycle) ValidateCaddy(ctx context.Context) error {
	if err := l.lock(ctx); err != nil {
		return err
	}
	defer l.unlock()
	return l.store.op.Validate()
}
