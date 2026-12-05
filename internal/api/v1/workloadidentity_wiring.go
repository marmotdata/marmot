package v1

import (
	"cmp"
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/hostidentity"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/pkg/config"
)

// newWorkloadIssuer makes Marmot an OIDC issuer for its own workloads, at
// workload_identity.issuer or, failing that, server.root_url. Systems trust
// that URL, so it must be https (http only on loopback). The signing keys
// forge every identity Marmot mints, so they are kept encrypted with the
// server's encryption key, and without one there is no issuer unless
// workload_identity.allow_unencrypted_key says this is a development
// server. A root URL that cannot be an issuer only leaves the issuer off;
// an issuer set explicitly that cannot be one stops the server, since
// someone meant it to work. It returns nil when there is no issuer.
func newWorkloadIssuer(cfg *config.Config, keys workloadidentity.KeyStore, encryptor *crypto.Encryptor, db *pgxpool.Pool) *workloadidentity.Issuer {
	wi := cfg.WorkloadIdentity
	explicit := wi.Issuer != ""
	raw := cmp.Or(wi.Issuer, cfg.Server.RootURL)
	if raw == "" {
		log.Info().Msg("No workload identity issuer: set server.root_url to this server's https address to let pipelines sign in with Marmot's identity")
		return nil
	}
	off := func(msg string, err error) *workloadidentity.Issuer {
		if explicit {
			log.Fatal().Err(err).Msg(msg)
		}
		log.Warn().Err(err).Msg(msg + "; pipelines cannot sign in with Marmot's identity")
		return nil
	}
	issuerURL, err := workloadidentity.ParseIssuer(raw)
	if err != nil {
		return off("The workload identity issuer must be this server's https origin, as the systems that trust it reach it", err)
	}
	switch {
	case encryptor != nil:
		keys = workloadidentity.EncryptedKeyStore{Inner: keys, Encryptor: encryptor}
	case !wi.AllowUnencryptedKey:
		return off("The workload identity issuer needs server.encryption_key to keep its signing keys encrypted", nil)
	default:
		log.Warn().Msg("workload_identity.allow_unencrypted_key is set: the signing keys, which forge every identity Marmot mints, are stored unencrypted. Use it for local development only")
	}
	issuer := workloadidentity.New(issuerURL, keys, workloadidentity.Options{
		Audit:           workloadidentity.PostgresAudit{DB: db},
		PipelineSubject: wi.PipelineSubject,
	})
	if err := issuer.Prepare(context.Background()); err != nil {
		log.Fatal().Err(err).Msg("Failed to prepare the workload identity signing keys")
	}
	if stored, err := issuer.StoredIssuer(context.Background()); err == nil && stored != "" && stored != issuerURL {
		log.Warn().Str("issuer", issuerURL).Str("previous", stored).Msg("The workload identity issuer has changed: systems set up to trust the previous issuer reject Marmot's tokens until they trust this one")
	}
	log.Info().Str("issuer", issuerURL).Str("pipeline_subject", issuer.PipelineSubjectForm()).Msg("Workload identity issuer ready")
	return issuer
}

// queryPipelineIdentity gives queries on a source that signs in with
// Marmot's identity the pipeline's tokens. With no issuer such a query is
// refused with the reason.
func queryPipelineIdentity(issuer *workloadidentity.Issuer) func(ctx context.Context, source *dataquery.Source, config map[string]any, actor string) (context.Context, error) {
	var minter runs.IdentityMinter
	if issuer != nil {
		minter = issuer
	}
	return func(ctx context.Context, source *dataquery.Source, config map[string]any, actor string) (context.Context, error) {
		schedule := &runs.Schedule{ID: source.ID, Name: source.Name, PluginID: source.PluginID}
		return runs.WithPipelineIdentity(ctx, minter, schedule, config, workloadidentity.OperationQuery, actor)
	}
}

// hostIdentityDetector offers Marmot's own identity wherever the server has
// an issuer, beside the cluster's service account where it runs in one.
func hostIdentityDetector(issuer *workloadidentity.Issuer) hostidentity.Detector {
	if issuer == nil {
		return hostidentity.Detector{}
	}
	return hostidentity.Detector{Issuer: issuer.IssuerURL(), JWKSURL: issuer.JWKSURL()}
}
