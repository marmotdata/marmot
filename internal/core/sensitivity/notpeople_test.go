package sensitivity

import "testing"

func TestWhatHasAWholeTableHeldIsNamed(t *testing.T) {
	for _, c := range []struct {
		of       Asset
		by, what string
	}{
		{Asset{Name: "orders", Tags: []string{"shop", "pii"}, Description: "Confidential."}, "tag", "pii"},
		{Asset{Name: "orders", Terms: []string{"Personal data"}}, "term", "Personal data"},
		{Asset{Name: "orders", Description: "Confidential. Ask before you use it."}, "description", ""},
		{Asset{Name: "medical_devices", Description: "PostgreSQL table shop.medical_devices in database shop"}, "name", ""},
		{Asset{Name: "medical_devices", Description: "Medical devices and who wears them"}, "description", ""},
		{Asset{Name: "orders", Description: "PostgreSQL table shop.orders in database shop"}, "", ""},
	} {
		if by, what := c.of.MarkedBy(); by != c.by || what != c.what {
			t.Errorf("%+v: held by %q %q", c.of, by, what)
		}
	}
}
