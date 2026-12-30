package runs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

var (
	ErrEncryptionNotConfigured = errors.New("encryption not configured: MARMOT_SERVER_ENCRYPTION_KEY must be set")
)

// GetEncryptor creates an encryptor from the config
func GetEncryptor(cfg *config.Config) (*crypto.Encryptor, error) {
	if cfg.Server.EncryptionKey == "" {
		return nil, ErrEncryptionNotConfigured
	}

	key, err := crypto.DecodeKey(cfg.Server.EncryptionKey)
	if err != nil {
		return nil, fmt.Errorf("invalid encryption key: %w", err)
	}

	return crypto.NewEncryptor(key)
}

// EncryptScheduleConfig encrypts sensitive fields in a schedule's config
func EncryptScheduleConfig(schedule *Schedule, encryptor *crypto.Encryptor) error {
	if schedule.Config == nil || encryptor == nil {
		return nil
	}

	return plugin.EncryptConfigForPlugin(schedule.PluginID, schedule.Config, encryptor)
}

// DecryptScheduleConfig decrypts sensitive fields in a schedule's config
func DecryptScheduleConfig(schedule *Schedule, encryptor *crypto.Encryptor) error {
	if schedule.Config == nil || encryptor == nil {
		return nil
	}

	return plugin.DecryptConfigForPlugin(schedule.PluginID, schedule.Config, encryptor)
}

// MaskScheduleConfig replaces sensitive fields in a schedule's config with plugin.SensitiveMask so stored secrets never leave the server, dropping the config entirely if the plugin's spec is unknown
func MaskScheduleConfig(schedule *Schedule) {
	if schedule.Config == nil {
		return
	}

	entry, err := plugin.GetRegistry().Get(schedule.PluginID)
	if err != nil {
		schedule.Config = nil
		return
	}

	schedule.Config = plugin.MaskSensitiveFieldsFromSpec(schedule.Config, entry.Meta.ConfigSpec)
}

// RedactScheduleConfig keeps only the settings every plugin shares, for callers who may view ingestion but not manage it
func RedactScheduleConfig(schedule *Schedule) {
	schedule.Config = plugin.SharedConfigFields(schedule.Config)
	if schedule.Certificate != nil {
		certificate := *schedule.Certificate
		certificate.Fingerprint = ""
		schedule.Certificate = &certificate
	}
}

// RedactJobRunConfig keeps only the settings every plugin shares and takes the connection detail out of the run's error, warnings and log, for callers who may view ingestion but not manage it
func RedactJobRunConfig(run *JobRun) {
	run.ErrorMessage = redactConnectionDetailPtr(run.ErrorMessage, run.Config)
	run.Log = redactConnectionDetailPtr(run.Log, run.Config)
	run.Warnings = redactWarnings(run.Warnings, run.Config)
	run.Missing = redactMissing(run.Missing, run.Config)
	run.Config = plugin.SharedConfigFields(run.Config)
}

// redactWarnings returns a copy, since a run being broadcast shares its warnings with the callers who may see everything.
func redactWarnings(warnings []string, config map[string]interface{}) []string {
	if len(warnings) == 0 {
		return nil
	}
	redacted := make([]string, len(warnings))
	for i, warning := range warnings {
		redacted[i] = redactConnectionDetail(warning, config)
	}
	return redacted
}

// redactMissing takes the same out of what a plugin said of the parts it found nothing of, in a copy as well.
func redactMissing(missing *plugin.MissingAssets, config map[string]interface{}) *plugin.MissingAssets {
	if missing == nil {
		return nil
	}
	redacted := *missing
	redacted.Reasons, redacted.Warnings = redactWarnings(missing.Reasons, config), redactWarnings(missing.Warnings, config)
	return &redacted
}

// namesOnly are the settings of Marmot's own plugins that only name what they find, so that a stored secret goes nowhere else when one changes. EKS and GKE have others for the cluster they reach.
var namesOnly = map[string]string{"kubernetes": "cluster_name", "eks": "cluster_name", "gke": "cluster_name"}

// ToolSwitches is what whoever saves a pipeline may do with its tools, and what is switched on.
type ToolSwitches struct {
	// Managed is set for someone who may manage tools and only when what is switched on was read.
	Managed bool
	On      []string
}

// RestoreMaskedScheduleConfig fills sensitive fields left as plugin.SensitiveMask in an incoming config from the previous decrypted config, returning a *plugin.SecretReentryError when the incoming config also changes how the source is reached. Whoever may manage tools may change what a core plugin's reads may see beside it, and what its writes may change only while none is switched on
func RestoreMaskedScheduleConfig(pluginID string, config, previous map[string]interface{}, tools ToolSwitches) error {
	entry, err := plugin.GetRegistry().Get(pluginID)
	if err != nil {
		return fmt.Errorf("getting plugin: %w", err)
	}

	if name := namesOnly[pluginID]; name != "" && previous != nil {
		previous = maps.Clone(previous)
		delete(previous, name)
		if v, ok := config[name]; ok {
			previous[name] = v
		}
	}
	var free []string
	if tools.Managed {
		free = plugin.ToolListSettings(pluginID, tools.On, entry.Meta.Tools)
	}
	return plugin.RestoreMaskedFieldsBeside(config, previous, entry.Meta.ConfigSpec, free)
}

// replacedPluginTimeout bounds each pass over one plugin's pipelines after the plugin moves to another version; the first pass holds up the version switch while it runs.
const replacedPluginTimeout = 2 * time.Minute

// replacedPluginAttempts is how many times a failed pass over a replaced plugin's pipelines is tried before it is left to the next restart.
const replacedPluginAttempts = 6

// defaultRetryBackoff waits 5 seconds before the second attempt and doubles each time, up to 2 minutes.
func defaultRetryBackoff(attempt int) time.Duration {
	return min(5*time.Second<<attempt, 2*time.Minute)
}

// retryBackoff is how long to wait after a failed attempt; tests shorten it.
var retryBackoff = defaultRetryBackoff

// EncryptPlaintextSecrets encrypts any sensitive config value stored in plaintext, such as nested secrets saved before nested fields were encrypted, skipping schedules whose plugin is not loaded. A schedule it cannot rewrite does not stop the rest; their errors are returned together.
func (s *ScheduleService) EncryptPlaintextSecrets(ctx context.Context, encryptor *crypto.Encryptor) error {
	return s.encryptPlaintextSecretsWhere(ctx, encryptor, func(*Schedule) bool { return true })
}

// WatchPluginVersions runs the pass EncryptPlaintextSecrets makes over a plugin's schedules each time the plugin moves to another version while Marmot runs, since the new version may mark settings sensitive that stored configs hold in plaintext, then settles the plugin so plaintext there fails closed again. A failed pass is tried again with a growing wait, in the background so the version switch is not held up. It must be called before anything can switch plugin versions, and returns a function that stops it.
func (s *ScheduleService) WatchPluginVersions(encryptor *crypto.Encryptor) func() {
	stopped := make(chan struct{})
	registry := plugin.GetRegistry()
	unregister := registry.OnReplace(func(entry *plugin.RegistryEntry) {
		pass := func() error {
			ctx, cancel := context.WithTimeout(context.Background(), replacedPluginTimeout)
			defer cancel()
			return fault.Try(fault.About{"plugin": entry.Meta.ID}, "Encrypting plaintext pipeline secrets failed", func() error {
				return s.encryptPlaintextSecretsWhere(ctx, encryptor, func(schedule *Schedule) bool { return schedule.PluginID == entry.Meta.ID })
			})
		}
		err := pass()
		if err == nil {
			registry.Settle(entry)
			return
		}
		log.Warn().Err(err).Str("plugin", entry.Meta.ID).Msg("Failed to encrypt plaintext pipeline secrets after a plugin version change, trying again")
		go func() {
			defer fault.Caught(fault.About{"plugin": entry.Meta.ID}, "Gave up encrypting plaintext pipeline secrets after a plugin version change; they are encrypted on the next restart")
			for attempt := 0; attempt < replacedPluginAttempts-1; attempt++ {
				select {
				case <-stopped:
					return
				case <-time.After(retryBackoff(attempt)):
				}
				if !registry.Current(entry) {
					return
				}
				if err = pass(); err == nil {
					registry.Settle(entry)
					return
				}
			}
			log.Error().Err(err).Str("plugin", entry.Meta.ID).Msg("Gave up encrypting plaintext pipeline secrets after a plugin version change; they are encrypted on the next restart")
		}()
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			unregister()
			close(stopped)
		})
	}
}

func (s *ScheduleService) encryptPlaintextSecretsWhere(ctx context.Context, encryptor *crypto.Encryptor, include func(*Schedule) bool) error {
	const pageSize = 100
	var errs []error
	for offset := 0; ; offset += pageSize {
		schedules, _, err := s.repo.ListSchedules(ctx, nil, pageSize, offset)
		if err != nil {
			return errors.Join(append(errs, fmt.Errorf("listing schedules: %w", err))...)
		}

		for _, schedule := range schedules {
			if !include(schedule) {
				continue
			}
			if err := s.encryptPlaintextSecrets(ctx, schedule, encryptor); err != nil {
				errs = append(errs, fmt.Errorf("schedule %s: %w", schedule.ID, err))
			}
		}

		if len(schedules) < pageSize {
			return errors.Join(errs...)
		}
	}
}

func (s *ScheduleService) encryptPlaintextSecrets(ctx context.Context, schedule *Schedule, encryptor *crypto.Encryptor) error {
	entry, err := plugin.GetRegistry().Get(schedule.PluginID)
	if err != nil || schedule.Config == nil {
		return nil
	}

	config := maps.Clone(schedule.Config)
	changed, err := plugin.EncryptPlaintextFields(config, entry.Meta.ConfigSpec, encryptor)
	if err != nil || !changed {
		return err
	}

	return s.repo.ReplaceScheduleConfig(ctx, schedule.ID, schedule.Config, config)
}
