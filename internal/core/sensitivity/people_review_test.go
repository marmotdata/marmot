package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// reviewTable is a table of the shop with columns written as "name type".
func reviewTable(name string, columns ...string) Asset {
	a := Asset{MRN: "mrn://asset/table/postgresql/shop.public." + strings.ToLower(name), Name: name}
	for _, c := range columns {
		n, typ, _ := strings.Cut(c, " ")
		a.Columns = append(a.Columns, Column{Name: n, Type: typ})
	}
	return a
}

func reviewClass(t *testing.T, statement, columns string, tables ...Asset) Held {
	t.Helper()
	assets := map[string]Asset{}
	var mrns []string
	for _, a := range tables {
		assets[a.MRN], mrns = a, append(mrns, a.MRN)
	}
	return NewClassifier(fakeCatalog{assets: assets}).Classify(t.Context(), rows(statement, strings.Split(columns, ","), mrns...))
}

// What a table about people says of one of them is held whatever language its name and its columns are in.
func TestReviewTextAboutAPersonIsHeldInTablesOfManyNames(t *testing.T) {
	for _, table := range strings.Fields("customers clientes personnes pessoas kunden klanten mitarbeiter müşteriler клиенты 顧客") {
		for _, column := range strings.Fields("name nombre nom nome kundenname remarks bemerkung observaciones feedback instagram licence_plate employer race hiv conviction trade_union manager apodo") {
			quoted := `"` + table + `"`
			a := reviewTable(table, "id integer", column+" text")
			s := "SELECT " + column + ", count(*) FROM " + quoted + " GROUP BY " + column
			held := reviewClass(t, s, column+",count", a)
			assert.NotEqual(t, Clean, held.Class, s)
			assert.NotEmpty(t, PickedBy(s, []Asset{a}), s)
		}
	}
}

// The questions people ask of their customers most keep their answers.
func TestReviewOrdinaryQuestionsAboutCustomersAreAnswered(t *testing.T) {
	customers := reviewTable("customers", "id integer", "first_name text", "status text", "plan text", "country text", "city text", "segment text", "created_at timestamp")
	orders := reviewTable("orders", "id integer", "customer_id integer", "total numeric")
	for _, q := range []struct{ statement, columns string }{
		{"SELECT status, count(*) FROM customers GROUP BY status", "status,count"},
		{"SELECT plan, count(*) FROM customers GROUP BY plan", "plan,count"},
		{"SELECT country, count(*) FROM customers GROUP BY country", "country,count"},
		{"SELECT city, count(*) FROM customers GROUP BY city", "city,count"},
		{"SELECT count(*) FROM customers WHERE created_at >= '2026-12-01'", "count"},
	} {
		assert.Equal(t, Clean, reviewClass(t, q.statement, q.columns, customers).Class, q.statement)
	}
	s := "SELECT c.segment, sum(o.total) AS revenue FROM orders o JOIN customers c ON c.id = o.customer_id GROUP BY c.segment"
	assert.Equal(t, Clean, reviewClass(t, s, "segment,revenue", orders, customers).Class, s)
}
