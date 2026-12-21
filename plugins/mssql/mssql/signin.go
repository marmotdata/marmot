package mssql

import (
	"context"
	"database/sql"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	mssqldb "github.com/microsoft/go-mssqldb"
)

// signInMethods are Marmot's identity on Azure SQL, with the step that
// makes the identity a database user, and a login for everything else.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		pluginsdk.AzureDatabaseSignIn(pluginsdk.TrustStep{
			Title: "Create the database user", Language: "sql",
			Text: "Run in each database Marmot catalogues, as an Entra administrator, naming the user after the app registration or managed identity.",
			Code: "CREATE USER [<identity-name>] FROM EXTERNAL PROVIDER;\nALTER ROLE db_datareader ADD MEMBER [<identity-name>];\nGRANT VIEW DEFINITION TO [<identity-name>];",
		}),
		{
			ID: "login", Label: "Login", Description: "Enter a SQL Server or Windows login and its password.",
			Fields: []string{"user", "password"}, Required: []string{"user", "password"},
		},
	}
}

// checkSignIn refuses a config that signs in two ways, or neither. An
// Entra ID token is never sent in the clear, so it turns encryption on.
func (c *Config) checkSignIn() error {
	if !c.Azure.Federated() {
		if c.User == "" || c.Password == "" {
			return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{
				Field: "user", Message: "sign in with a login and its password, or with Marmot's identity on Azure",
			}}}
		}
		return nil
	}
	if c.User != "" || c.Password != "" {
		return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{
			Field: "password", Message: "signing in with Marmot's identity needs no login; remove user and password",
		}}}
	}
	c.Encrypt = true
	return nil
}

// open opens a pool on one database. One signing in with Marmot's identity
// asks for a fresh Entra ID token for each connection; ctx is the call's,
// which carries its identity token.
func (c *Config) open(ctx context.Context, database, app string) (*sql.DB, error) {
	if !c.Azure.Federated() {
		return sql.Open("sqlserver", c.dsnAs(database, app))
	}
	connector, err := mssqldb.NewConnectorWithAccessTokenProvider(c.dsnAs(database, app), func(context.Context) (string, error) {
		return c.Azure.Token(ctx, pluginsdk.AzureSQLScope)
	})
	if err != nil {
		return nil, fmt.Errorf("signing in with Marmot's identity: %w", err)
	}
	return sql.OpenDB(connector), nil
}
