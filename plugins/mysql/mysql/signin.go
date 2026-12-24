package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// signInMethods are Marmot's identity on Amazon RDS and Cloud SQL, with the step that makes
// the identity a database user, and a password for everything else.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		pluginsdk.AWSDatabaseSignIn(pluginsdk.TrustStep{
			Title: "Create the database user", Language: "sql",
			Text: "Then grant the user read access to what Marmot catalogues.",
			Code: "CREATE USER '{{config.user}}' IDENTIFIED WITH AWSAuthenticationPlugin AS 'RDS' REQUIRE SSL;",
		}),
		pluginsdk.GCPDatabaseSignIn(pluginsdk.TrustStep{
			Title: "Add the service account as a database user", Language: "sh",
			Text: "Then grant the user read access to what Marmot catalogues.",
			Code: "gcloud sql users create {{config.gcp.service_account}} \\\n  --instance=<instance> --type=cloud_iam_service_account",
		}),
		{
			ID: "password", Label: "Password", Description: "Enter the password of a database user.",
			Fields: []string{"password"},
		},
	}
}

// identities are the ways the config may sign in with Marmot's identity.
func (c *Config) identities() []pluginsdk.DatabaseIdentity {
	return []pluginsdk.DatabaseIdentity{c.AWS, c.GCP}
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

// open opens a pool for one database. One signing in with Marmot's identity asks for
// a fresh password for each connection, since each lasts only minutes, and
// sends it as the cleartext the clouds' IAM sign-in expects, inside TLS.
// ctx is the call's, which carries its identity token.
func (c *Config) open(ctx context.Context, database string) (*sql.DB, error) {
	cfg := c.driverConfig(database)
	if c.federated() {
		cfg.Passwd = ""
		cfg.AllowCleartextPasswords = true
		err := cfg.Apply(mysql.BeforeConnect(func(_ context.Context, conn *mysql.Config) error {
			password, err := c.identityPassword(ctx)
			conn.Passwd = password
			return err
		}))
		if err != nil {
			return nil, fmt.Errorf("signing in with Marmot's identity: %w", err)
		}
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("opening connection: %w", err)
	}
	return sql.OpenDB(connector), nil
}

// driverConfig holds the connection settings for one database. They go to the driver as they are, not as a string it would have to take apart again.
func (c *Config) driverConfig(database string) *mysql.Config {
	cfg := mysql.NewConfig()
	cfg.User = c.User
	cfg.Passwd = c.Password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port))
	cfg.DBName = database
	cfg.TLSConfig = c.TLS
	cfg.ParseTime = true
	cfg.Timeout = 15 * time.Second
	return cfg
}

func (c *Config) identityPassword(ctx context.Context) (string, error) {
	endpoint := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	password, _, err := pluginsdk.DatabasePassword(ctx, endpoint, c.User, "", c.identities()...)
	return password, err
}
