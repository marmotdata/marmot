package postgresql

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestShowsSecret(t *testing.T) {
	for _, sql := range []string{
		"SELECT 'host=erp password=hunter2'", "SELECT 'host=erp passwd = ''hunter2'''", "SELECT 'Server=erp;Pwd=hunter2'", "SELECT 'postgres://reader:hunter2@erp/shop'",
		"SELECT 'postgres://reader:hun''ter2@erp/shop'", `SELECT '{"password": "hunter2"}'`, "SELECT 'https://api/x?api_key=hunter2'", "SELECT 'Authorization: Bearer hunter2'",
		"SELECT 'aws_secret_access_key=hunter2'", "SELECT 1 -- password: hunter2", "SELECT 1 /* token=hunter2 */", "SELECT pgp_sym_decrypt(card, 'hunter2') FROM t", "SELECT AES_DECRYPT(card, 'hunter2') FROM t",
	} {
		assert.True(t, showsSecret(sql), sql)
	}
	for _, sql := range []string{
		"SELECT 1 FROM t WHERE password = ''", "SELECT 1 FROM a JOIN b ON a.password = b.password", "SELECT 'http://h:80/a@b'", "SELECT 'token: ' || id",
		"SELECT token, description FROM t WHERE kind = 'bearer'", "SELECT 'it''s' AS a, password = 'x' AS b FROM t", "SELECT 'secret santa'",
	} {
		assert.False(t, showsSecret(sql), sql)
	}
}
