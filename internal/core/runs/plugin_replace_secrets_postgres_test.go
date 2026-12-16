package runs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
)

func testEncryptor(t *testing.T) *crypto.Encryptor {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	return enc
}

// tokenPluginVersions is a plugin whose token setting becomes sensitive in its next version.
func tokenPluginVersions(id string) (before, after pluginsdk.Meta) {
	before = pluginsdk.Meta{ID: id, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "token"}, {Name: "settings"}}}
	after = pluginsdk.Meta{ID: id, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "token", Sensitive: true}, {Name: "settings", Type: pluginsdk.FieldTypePassword, Sensitive: true}}}
	return before, after
}

func watchVersions(t *testing.T, svc *ScheduleService, enc *crypto.Encryptor) {
	t.Helper()
	stop := svc.WatchPluginVersions(enc)
	t.Cleanup(stop)
}

// A plugin updated while Marmot runs may mark a setting sensitive that stored pipelines hold in plaintext: their runs keep working and the stored values are encrypted without waiting for a restart.
func TestPluginReplace_EncryptsSettingsThatJustBecameSensitive(t *testing.T) {
	before, after := tokenPluginVersions("runs-replace-secrets")
	plugin.GetRegistry().Replace(before, nil)
	t.Cleanup(func() { plugin.GetRegistry().Replace(before, nil) })
	enc := testEncryptor(t)
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	created, err := svc.CreateSchedule(ctx, "replace-secrets", before.ID, map[string]interface{}{"host": "db", "token": "tok-abcdef123456", "settings": map[string]interface{}{"auth": "user:secret"}}, "", true, false, false, nil)
	require.NoError(t, err)
	watchVersions(t, svc, enc)

	plugin.GetRegistry().Replace(after, nil)

	stored, err := svc.GetSchedule(ctx, created.ID)
	require.NoError(t, err)
	auth, _ := stored.Config["settings"].(map[string]interface{})["auth"].(string)
	token, _ := stored.Config["token"].(string)
	assert.True(t, crypto.LooksEncrypted(auth), "the stored map value is encrypted once the plugin is replaced")
	assert.True(t, crypto.LooksEncrypted(token), "the stored token is encrypted once the plugin is replaced")

	require.NoError(t, DecryptScheduleConfig(stored, enc), "a run reads the config")
	assert.Equal(t, "tok-abcdef123456", stored.Config["token"])
	assert.Equal(t, map[string]interface{}{"auth": "user:secret"}, stored.Config["settings"])
}

// A run that reads the config before the stored values are encrypted still gets the plaintext value rather than failing.
func TestPluginReplace_ARunBeforeTheStoredValuesAreEncryptedStillReadsThem(t *testing.T) {
	before, after := tokenPluginVersions("runs-replace-window")
	plugin.GetRegistry().Replace(before, nil)
	t.Cleanup(func() { plugin.GetRegistry().Replace(before, nil) })
	enc := testEncryptor(t)

	plugin.GetRegistry().Replace(after, nil)
	schedule := &Schedule{PluginID: before.ID, Config: map[string]interface{}{"host": "db", "token": "tok-abcdef123456"}}

	require.NoError(t, DecryptScheduleConfig(schedule, enc))
	assert.Equal(t, "tok-abcdef123456", schedule.Config["token"])
}

// flakyListRepo fails listing schedules a set number of times before passing through.
type flakyListRepo struct {
	ScheduleRepository
	mu    sync.Mutex
	fails int
}

func (r *flakyListRepo) ListSchedules(ctx context.Context, enabled *bool, limit, offset int) ([]*Schedule, int, error) {
	r.mu.Lock()
	if r.fails > 0 {
		r.fails--
		r.mu.Unlock()
		return nil, 0, errors.New("database unavailable")
	}
	r.mu.Unlock()
	return r.ScheduleRepository.ListSchedules(ctx, enabled, limit, offset)
}

// A pass that fails, say because the database is briefly unavailable, is tried again a few times rather than leaving the stored values in plaintext until the next restart.
func TestPluginReplace_TriesAFailedPassAgain(t *testing.T) {
	retryBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { retryBackoff = defaultRetryBackoff })
	before, after := tokenPluginVersions("runs-replace-retry")
	plugin.GetRegistry().Replace(before, nil)
	t.Cleanup(func() { plugin.GetRegistry().Replace(before, nil) })
	enc := testEncryptor(t)
	repo, ctx := newPostgresRepo(t)
	flaky := &flakyListRepo{ScheduleRepository: repo}
	svc := NewScheduleService(flaky)
	created, err := svc.CreateSchedule(ctx, "replace-retry", before.ID, map[string]interface{}{"host": "db", "token": "tok-abcdef123456"}, "", true, false, false, nil)
	require.NoError(t, err)
	watchVersions(t, svc, enc)
	flaky.mu.Lock()
	flaky.fails = 2
	flaky.mu.Unlock()

	plugin.GetRegistry().Replace(after, nil)

	require.Eventually(t, func() bool {
		stored, err := svc.GetSchedule(ctx, created.ID)
		if err != nil {
			return false
		}
		token, _ := stored.Config["token"].(string)
		return crypto.LooksEncrypted(token)
	}, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		return DecryptScheduleConfig(&Schedule{PluginID: before.ID, Config: map[string]interface{}{"token": "plaintext-token"}}, enc) != nil
	}, 5*time.Second, 20*time.Millisecond, "once the pass succeeds plaintext fails closed again")
}

// stuckRowRepo refuses to rewrite one schedule's config.
type stuckRowRepo struct {
	ScheduleRepository
	stuckID string
}

func (r *stuckRowRepo) ReplaceScheduleConfig(ctx context.Context, id string, previous, config map[string]interface{}) error {
	if id == r.stuckID {
		return errors.New("row locked")
	}
	return r.ScheduleRepository.ReplaceScheduleConfig(ctx, id, previous, config)
}

// One schedule that cannot be rewritten must not leave every schedule after it in plaintext.
func TestEncryptPlaintextSecrets_CarriesOnPastAScheduleItCannotRewrite(t *testing.T) {
	before, after := tokenPluginVersions("runs-stuck-row")
	plugin.GetRegistry().Replace(after, nil)
	t.Cleanup(func() { plugin.GetRegistry().Replace(before, nil) })
	enc := testEncryptor(t)
	repo, ctx := newPostgresRepo(t)
	stuck := &stuckRowRepo{ScheduleRepository: repo}
	svc := NewScheduleService(stuck)
	first, err := svc.CreateSchedule(ctx, "a-stuck", after.ID, map[string]interface{}{"token": "tok-abcdef123456"}, "", true, false, false, nil)
	require.NoError(t, err)
	second, err := svc.CreateSchedule(ctx, "b-fine", after.ID, map[string]interface{}{"token": "tok-abcdef123456"}, "", true, false, false, nil)
	require.NoError(t, err)
	stuck.stuckID = first.ID

	assert.Error(t, svc.EncryptPlaintextSecrets(ctx, enc), "the failure is still reported")

	stored, err := svc.GetSchedule(ctx, second.ID)
	require.NoError(t, err)
	token, _ := stored.Config["token"].(string)
	assert.True(t, crypto.LooksEncrypted(token))
}
