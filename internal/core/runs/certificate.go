package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/safetext"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Bounds on what a plugin says of its server, which a page shows in a sentence of its own.
const (
	maxCertificateProduct = 60
	maxCertificateWhere   = 200
	// MaxCertificateActor bounds in bytes how long the name kept of who trusts a certificate is, with what is said beside it.
	MaxCertificateActor = 200
)

// UntrustedCertificate is the certificate a connection test stopped at. Marmot never trusts one by itself: a person compares the fingerprint and stores it in the config field certificate_fingerprint.
type UntrustedCertificate struct {
	Fingerprint string `json:"fingerprint"`
	// Product is what the person calls the server, and Where completes "compare it with". Both are the plugin's words and either may be empty.
	Product string `json:"product,omitempty"`
	Where   string `json:"where,omitempty"`
	// Changed is true when another certificate was trusted before, which is also what someone between Marmot and the server looks like. A client warns and never offers to trust it in one step.
	Changed bool `json:"changed"`
	// RanBefore is true when it counts as changed because the pipeline ran well before without trusting any certificate, so what the server showed then proved who it is or was not looked at.
	RanBefore bool `json:"ran_before,omitempty"`
	// TrustedFingerprint is the one trusted before, with who trusted it and when where Marmot kept that.
	TrustedFingerprint string     `json:"trusted_fingerprint,omitempty"`
	TrustedBy          string     `json:"trusted_by,omitempty"`
	TrustedAt          *time.Time `json:"trusted_at,omitempty"`
} // @name UntrustedCertificate

// TrustedCertificate is the certificate a pipeline was last told to trust, by whom and when. It is kept when the setting is emptied, so that another certificate still counts as a changed one.
type TrustedCertificate struct {
	// Fingerprint is left out for who may not see the pipeline's settings.
	Fingerprint string `json:"fingerprint,omitempty"`
	// InUse is false once the pipeline's settings no longer name this certificate.
	InUse bool `json:"in_use"`
	// TrustedBy and TrustedAt are empty when an older release wrote the setting, which kept neither.
	TrustedBy string     `json:"trusted_by,omitempty"`
	TrustedAt *time.Time `json:"trusted_at,omitempty"`
} // @name TrustedCertificate

// untrustedCertificate returns the certificate err stopped at, or nil when it is about something else.
func untrustedCertificate(err error) *UntrustedCertificate {
	var refused *pluginsdk.CertificateError
	if !errors.As(err, &refused) {
		return nil
	}
	fingerprint, unreadable := pluginsdk.ParseFingerprint(refused.Fingerprint)
	if unreadable != nil {
		return nil
	}
	return &UntrustedCertificate{
		Fingerprint: fingerprint,
		Product:     safetext.Truncate(safetext.Line(refused.Product), maxCertificateProduct),
		Where:       safetext.Truncate(safetext.Line(refused.Where), maxCertificateWhere),
		Changed:     refused.Changed,
	}
}

// CertificateFingerprint is the fingerprint a config trusts, or empty when it trusts none.
func CertificateFingerprint(config map[string]interface{}) string {
	text, _ := config[pluginsdk.CertificateFingerprintField].(string)
	fingerprint, err := pluginsdk.ParseFingerprint(text)
	if err != nil {
		return ""
	}
	return fingerprint
}

// CheckCertificateField refuses a config that names a certificate in a way only the plugin would read: plugins match a setting's name whatever its case, while Marmot looks for the exact one to see who may trust it.
func CheckCertificateField(config map[string]interface{}) error {
	for name, value := range config {
		if !strings.EqualFold(name, pluginsdk.CertificateFingerprintField) {
			continue
		}
		if name != pluginsdk.CertificateFingerprintField {
			return fmt.Errorf("the setting %q must be written as %s", name, pluginsdk.CertificateFingerprintField)
		}
		if value == nil || value == "" {
			continue
		}
		// What cannot be read here is refused, because a plugin might read it all the same.
		text, _ := value.(string)
		if _, err := pluginsdk.ParseFingerprint(text); err != nil {
			return fmt.Errorf("the setting %s cannot be read: %w", pluginsdk.CertificateFingerprintField, err)
		}
	}
	return nil
}

// Compare says what is known of the certificate trusted before: config is the one that was tested and stored the pipeline as it is saved, nil for a new one. A certificate other than the last one the pipeline was told to trust counts as changed even when the setting was emptied, so emptying it does not bring the single step back.
func (c *UntrustedCertificate) Compare(config map[string]interface{}, stored *Schedule) {
	c.TrustedFingerprint = CertificateFingerprint(config)
	// Marmot knows this by itself, whatever the plugin says.
	c.Changed = c.Changed || c.differs()
	if stored == nil {
		return
	}
	last := CertificateFingerprint(stored.Config)
	if last == "" && stored.Certificate != nil {
		last = stored.Certificate.Fingerprint
	}
	if c.TrustedFingerprint == "" && last != c.Fingerprint {
		c.TrustedFingerprint = last
	}
	c.Changed = c.Changed || c.differs()
	if stored.Certificate != nil && c.TrustedFingerprint == stored.Certificate.Fingerprint {
		c.TrustedBy, c.TrustedAt = stored.Certificate.TrustedBy, stored.Certificate.TrustedAt
	}
}

// CompareCertificate is Compare for a pipeline whose runs are known too: one that ran well without ever trusting a certificate does not meet its server for the first time.
func (s *ScheduleService) CompareCertificate(ctx context.Context, c *UntrustedCertificate, config map[string]interface{}, stored *Schedule) error {
	c.Compare(config, stored)
	if c.Changed || stored == nil || stored.Certificate != nil || CertificateFingerprint(stored.Config) != "" {
		return nil
	}
	succeeded := JobStatusSucceeded
	ran, _, err := s.repo.ListJobRuns(ctx, &stored.ID, &succeeded, 1, 0)
	if err != nil {
		return fmt.Errorf("looking for a run that succeeded: %w", err)
	}
	c.RanBefore = len(ran) > 0
	c.Changed = c.RanBefore
	return nil
}

// CertificateSetting is the setting as a config holds it, for seeing whether it changed since it was read.
func CertificateSetting(config map[string]interface{}) string {
	text, _ := config[pluginsdk.CertificateFingerprintField].(string)
	return text
}

// differs reports whether another certificate than the one shown was trusted.
func (c *UntrustedCertificate) differs() bool {
	return c.TrustedFingerprint != "" && c.TrustedFingerprint != c.Fingerprint
}

// stampCertificate records on schedule who changed which certificate it trusts, before is its config until now and by who writes it. A write that leaves the certificate alone leaves that alone too. What it returns writes the change to the log, for when the write went through.
func stampCertificate(schedule *Schedule, before map[string]interface{}, by string) (written func()) {
	is, was := CertificateFingerprint(schedule.Config), CertificateFingerprint(before)
	if is == was {
		return func() {}
	}
	switch kept := schedule.Certificate; {
	case is != "":
		now := time.Now()
		schedule.Certificate = &TrustedCertificate{Fingerprint: is, InUse: true, TrustedBy: safetext.Truncate(safetext.Line(by), MaxCertificateActor), TrustedAt: &now}
	case kept != nil && kept.Fingerprint == was:
		schedule.Certificate = &TrustedCertificate{Fingerprint: was, TrustedBy: kept.TrustedBy, TrustedAt: kept.TrustedAt}
	default:
		schedule.Certificate = &TrustedCertificate{Fingerprint: was}
	}
	return func() {
		log.Info().Str("pipeline", schedule.Name).Str("by", by).Str("fingerprint", is).Msg("The certificate a pipeline trusts changed")
	}
}

// certificateColumns are what the store keeps of the last certificate trusted.
func certificateColumns(schedule *Schedule) (fingerprint, by *string, at *time.Time) {
	if schedule.Certificate == nil {
		return nil, nil, nil
	}
	if schedule.Certificate.TrustedBy != "" {
		by = &schedule.Certificate.TrustedBy
	}
	return &schedule.Certificate.Fingerprint, by, schedule.Certificate.TrustedAt
}

// MarkJobRunCertificate records that a run stopped at a certificate that is not trusted.
func (s *ScheduleService) MarkJobRunCertificate(ctx context.Context, id string) error {
	return s.repo.MarkJobRunCertificate(ctx, id)
}

func (r *SchedulePostgresRepository) MarkJobRunCertificate(ctx context.Context, id string) error {
	_, err := r.db.Exec(ctx, `UPDATE ingestion_job_runs SET certificate_not_trusted = TRUE WHERE id = $1`, id)
	return err
}
