package postgresql

import (
	"context"
	"net"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// signInMethods are Marmot's identity on Amazon RDS, Cloud SQL and Azure,
// each with the step that makes the identity a database user, and a
// password for everything else.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		pluginsdk.AWSDatabaseSignIn(pluginsdk.TrustStep{
			Title: "Create the database user", Language: "sql",
			Text: "Run as a user with rds_superuser, then grant the user read access to what Marmot catalogues.",
			Code: "CREATE USER {{config.user}};\nGRANT rds_iam TO {{config.user}};",
		}),
		pluginsdk.GCPDatabaseSignIn(pluginsdk.TrustStep{
			Title: "Add the service account as a database user", Language: "sh",
			Text: "Then grant the user read access to what Marmot catalogues.",
			Code: "gcloud sql users create {{config.user}} \\\n  --instance=<instance> --type=cloud_iam_service_account",
		}),
		pluginsdk.AzureDatabaseSignIn(pluginsdk.TrustStep{
			Title: "Create the database user", Language: "sql",
			Text: "Run in the postgres database as the server's Entra administrator, naming the role after the app registration or managed identity.",
			Code: "SELECT * FROM pgaadauth_create_principal('{{config.user}}', false, false);",
		}),
		{
			ID: "password", Label: "Password", Description: "Enter the password of a database user.",
			Fields: []string{"password"},
		},
	}
}

// identities are the ways the config may sign in with Marmot's identity.
func (c *Config) identities() []pluginsdk.DatabaseIdentity {
	return []pluginsdk.DatabaseIdentity{c.AWS, c.GCP, c.Azure}
}

// federated reports whether the config signs in with Marmot's identity.
func (c *Config) federated() bool {
	for _, id := range c.identities() {
		if id.Federated() {
			return true
		}
	}
	return false
}

// signIn makes each new connection of a pool signing in with Marmot's
// identity ask for a fresh password, since each lasts only minutes. ctx
// is the call's, which carries its identity token.
func (c *Config) signIn(ctx context.Context, pool *pgxpool.Config) {
	if !c.federated() {
		return
	}
	pool.BeforeConnect = func(_ context.Context, conn *pgx.ConnConfig) error {
		password, err := c.identityPassword(ctx)
		conn.Password = password
		return err
	}
}

func (c *Config) identityPassword(ctx context.Context) (string, error) {
	endpoint := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	password, _, err := pluginsdk.DatabasePassword(ctx, endpoint, c.User, pluginsdk.AzureOSSRDBMSScope, c.identities()...)
	return password, err
}
