package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func tableOf(provider, path, name string) Asset {
	return Asset{MRN: "mrn://asset/table/" + provider + "/" + strings.ToLower(path), Name: name, Columns: []Column{{Name: "status"}, {Name: "closed_at"}, {Name: "note"}, {Name: "salary"}, {Name: "état"}}}
}

func TestATableOfAnyLettersMayBeCounted(t *testing.T) {
	c := testCatalog()
	latin := tableOf("postgresql", "shop.public.aufträge", "aufträge")
	other := tableOf("postgresql", "shop.public.заказы", "заказы")
	schema := tableOf("postgresql", "shop.größe.orders", "orders")
	capital := tableOf("postgresql", "shop.public.größe", "Größe")
	people := tableOf("postgresql", "shop.public.user_aufträge", "user_aufträge")
	for _, a := range []Asset{latin, other, schema, capital, people} {
		c.assets[a.MRN] = a
	}
	classify := func(statement string, results int, mrns ...string) Class {
		columns := result(results)
		if results == 2 {
			columns = []string{"status", "count"}
		}
		return NewClassifier(c).Classify(t.Context(), Origin{Kind: Rows, Source: "shop", Statement: statement, Columns: columns, MRNs: mrns}).Class
	}
	for _, s := range []struct {
		statement string
		results   int
		table     Asset
	}{
		{`SELECT count(*), count("closed_at"), count("état") FROM public."aufträge"`, 3, latin},
		{`SELECT "status", count(*) FROM public."aufträge" GROUP BY "status" LIMIT 22`, 2, latin},
		{`SELECT a.status, count(*) FROM "aufträge" a GROUP BY a.status`, 2, latin},
		{`SELECT count(*), count("closed_at"), count("état") FROM public."заказы"`, 3, other},
		{`SELECT "status", count(*) FROM public."заказы" GROUP BY "status"`, 2, other},
		{`SELECT "status", count(*) FROM "größe".orders GROUP BY "status"`, 2, schema},
		{`SELECT "status", count(*) FROM public."Größe" GROUP BY "status"`, 2, capital},
	} {
		assert.Equal(t, Clean, classify(s.statement, s.results, s.table.MRN), s.statement)
	}
	for _, s := range []struct {
		statement string
		results   int
		table     Asset
	}{
		// The lists of words may not know that it is about people, which matters for a note and not for a status
		{`SELECT "note", count(*) FROM public."заказы" GROUP BY "note"`, 2, other},
		{`SELECT "note", count(*) FROM public."user_aufträge" GROUP BY "note"`, 2, people},
		{`SELECT "salary", count(*) FROM public."aufträge" GROUP BY "salary"`, 2, latin},
		{`SELECT "état", count(*) FROM public."aufträge" GROUP BY "état"`, 2, latin},
		{`SELECT "status", count("état") FROM public."aufträge" GROUP BY "status"`, 2, latin},
		// Not the one that is catalogued
		{`SELECT count(*) FROM public."größe"`, 1, capital},
		{`SELECT count(*) FROM public."Aufträge"`, 1, latin},
		{`SELECT count(*) FROM other."aufträge"`, 1, latin},
		{"SELECT count(*) FROM public.\"auftra\u0308ge\"", 1, latin},
		{"SELECT count(*) FROM public.\"aufträge\u200b\"", 1, latin},
		{`SELECT count(*) FROM public.aufträge`, 1, latin},
		{`SELECT count(*) FROM "aufträge" "größe"`, 1, latin},
		{`SELECT count(*) FROM public."aufträge", shut`, 1, latin},
		{`SELECT status, count(*) FROM "aufträge" JOIN "größe" ON true GROUP BY status`, 2, latin},
		// Only counts read such a name
		{`SELECT "status" FROM public."aufträge"`, 1, latin},
		{`SELECT * FROM public."aufträge"`, 5, latin},
		{`SELECT count(*) FROM (SELECT status FROM public."aufträge") x`, 1, latin},
		{`WITH "aufträge" AS (SELECT 1) SELECT status, count(*) FROM "aufträge" GROUP BY status`, 2, latin},
	} {
		assert.NotEqual(t, Clean, classify(s.statement, s.results, s.table.MRN), s.statement)
	}
}
