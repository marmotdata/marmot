package tasks

import (
	"context"
	"errors"
	"fmt"

	"github.com/marmotdata/marmot/internal/core/serviceaccount"
)

// ownerLostAccount is the ErrRunAsUnavailable of a task whose service account may still act and whose owner may no longer have it do so.
type ownerLostAccount struct{ why string }

func (e *ownerLostAccount) Error() string        { return e.why }
func (e *ownerLostAccount) Is(target error) bool { return target == ErrRunAsUnavailable }

// actsAs is Access.Resolve for what a task runs as, once it is sure that owner may still have it run so. A person's own access is all their task has, so only a service account has to be asked about: choosing it took a right its owner can lose. Like Resolve it is asked afresh each time.
func (s *Service) actsAs(ctx context.Context, owner *TaskOwner, runAs RunAs) (Identity, error) {
	id, err := s.access.Resolve(ctx, runAs)
	if err != nil {
		return nil, err
	}
	if runAs.Type != RunAsServiceAccount || owner.is(RunAsServiceAccount, runAs.ID) {
		return id, nil
	}
	if owner == nil {
		return nil, &ownerLostAccount{fmt.Sprintf("This agent runs as the service account %s and has no owner any more", runAs.Name)}
	}
	lost := &ownerLostAccount{fmt.Sprintf("%s owns this agent and may no longer run agents as the service account %s", owner.Name, runAs.Name)}
	who, err := s.access.Resolve(ctx, RunAs{Type: owner.Type, ID: owner.ID, Name: owner.Name})
	if errors.Is(err, ErrRunAsUnavailable) {
		return nil, lost
	}
	if err != nil {
		return nil, fmt.Errorf("resolving who owns the task: %w", err)
	}
	sa, err := s.accounts.Get(ctx, runAs.ID)
	if errors.Is(err, serviceaccount.ErrNotFound) {
		return nil, fmt.Errorf("%w: service account %s no longer exists", ErrRunAsUnavailable, runAs.Name)
	}
	if err != nil {
		return nil, fmt.Errorf("reading service account: %w", err)
	}
	err = s.access.MayRunAs(ctx, who.Principal(), sa)
	if errors.Is(err, ErrServiceAccountForbidden) {
		return nil, lost
	}
	if err != nil {
		return nil, fmt.Errorf("asking whether its owner may use the service account: %w", err)
	}
	return id, nil
}
