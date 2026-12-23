package chatops

import (
	"context"
	"errors"
)

// settingApprove is the instance_settings key that holds whether changes may be approved from chat.
const settingApprove = "chat.approve_from_chat"

// approveKey is the configuration key that wins over it.
const approveKey = "chat.approve_from_chat"

// ErrApproveFixed is returned for a change to a setting that Marmot's configuration makes.
var ErrApproveFixed = errors.New("this is set by " + approveKey + " in Marmot's configuration, so change it there")

// Settings are the instance's choices about chat.
type Settings struct {
	// ApproveFromChat lets people approve changes from a direct message.
	ApproveFromChat bool `json:"approve_from_chat"`
	// ApproveFromConfig is set when Marmot's configuration makes that choice, so it cannot be changed here.
	ApproveFromConfig bool `json:"approve_from_config,omitempty"`
} // @name ChatSettings

type storedApproval struct {
	Allowed *bool `json:"allowed"`
}

// Settings returns the choices in force. An error means they cannot be read, and approving from chat is then refused.
func (s *Service) Settings(ctx context.Context) (Settings, error) {
	if s.cfg.ApproveFromChat != nil {
		return Settings{ApproveFromChat: *s.cfg.ApproveFromChat, ApproveFromConfig: true}, nil
	}
	if s.settings == nil {
		return Settings{}, errors.New("no store for the chat settings")
	}
	var stored storedApproval
	found, err := s.settings.Get(ctx, settingApprove, &stored)
	if err != nil {
		return Settings{}, err
	}
	if !found {
		return Settings{ApproveFromChat: true}, nil
	}
	if stored.Allowed == nil {
		return Settings{}, errors.New("the setting " + settingApprove + " does not say yes or no")
	}
	return Settings{ApproveFromChat: *stored.Allowed}, nil
}

// SetApproveFromChat decides whether changes may be approved from a direct message, and records the user who chose. Who may do so is checked by the caller.
func (s *Service) SetApproveFromChat(ctx context.Context, allowed bool, userID string) (Settings, error) {
	if s.cfg.ApproveFromChat != nil {
		if *s.cfg.ApproveFromChat != allowed {
			return Settings{}, ErrApproveFixed
		}
		return s.Settings(ctx)
	}
	if s.settings == nil {
		return Settings{}, errors.New("no store for the chat settings")
	}
	if err := s.settings.Set(ctx, settingApprove, storedApproval{Allowed: &allowed}, userID); err != nil {
		return Settings{}, err
	}
	return Settings{ApproveFromChat: allowed}, nil
}
