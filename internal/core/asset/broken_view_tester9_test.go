package asset

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// MySQL 8.4 gives a view it can't open this comment, and so it does for one whose definer has lost a right. Seen with the real plugin and server at 967dd44ed.
func TestTheErrorMySQLPutsInAViewsCommentIsNobodysWord(t *testing.T) {
	broken, madeUp, about := "View 'shop.v' references invalid table(s) or column(s) or function(s) or definer/invoker of view lack rights to use them", "MySQL view shop.v in database shop", "Orders not shipped yet"
	merged := MergeContributions([]Contribution{
		{Writer: "warehouse", Role: RoleNative, Fields: ContributionFields{Providers: []string{"MySQL"}, Description: &madeUp, Metadata: map[string]interface{}{"schema": "shop", "table_name": "v", "database": "shop", "comment": broken}}},
		{Writer: "dbt", Role: RoleFederated, Fields: ContributionFields{Providers: []string{"MySQL"}, Description: &about}},
	})
	assert.Equal(t, about, *merged.Description)
}
