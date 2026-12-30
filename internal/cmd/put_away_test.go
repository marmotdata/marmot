package cmd

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/cmd/output"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestPutAwayCommand(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	repo := asset.NewPostgresRepository(db, noMetrics{})
	service := asset.NewService(repo)
	id := func(name string) string {
		mrn := "mrn://asset/table/postgresql/" + name
		a, err := service.Create(ctx, asset.CreateInput{Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "test", Writer: "run:warehouse/postgresql", Role: asset.RoleNative})
		require.NoError(t, err)
		return a.ID
	}
	away := func(name string) string {
		one := id(name)
		_, err := db.Exec(ctx, `UPDATE assets SET user_description = 'Refunds are left out' WHERE id = $1`, one)
		require.NoError(t, err)
		left, err := service.WithdrawByRun(ctx, one, "run:warehouse/postgresql")
		require.NoError(t, err)
		require.True(t, left.PutAway)
		return one
	}
	run := func(a putAwayAsked) (string, error) {
		var out bytes.Buffer
		err := a.run(ctx, db, &out, output.NewPrinter("table", &out))
		return out.String(), err
	}
	must := func(a putAwayAsked) string {
		out, err := run(a)
		require.NoError(t, err)
		return out
	}

	assert.Contains(t, must(putAwayAsked{}), "Nothing is put away")
	orders, sales, items := away("orders"), away("sales"), away("items")
	list := must(putAwayAsked{})
	for _, want := range []string{orders, "mrn://asset/table/postgresql/orders", "warehouse"} {
		assert.Contains(t, list, want)
	}
	assert.NotContains(t, list, "Refunds")
	assert.Contains(t, must(putAwayAsked{id: orders, words: true}), "Refunds are left out")

	const ordersMRN = "mrn://asset/table/postgresql/orders"
	assert.Contains(t, must(putAwayAsked{id: ordersMRN, words: true}), "Refunds are left out")
	assert.Contains(t, must(putAwayAsked{id: ordersMRN, giveBack: true}), "Items: 1")
	_, err := run(putAwayAsked{id: "mrn://asset/table/postgresql/unheard", words: true})
	require.ErrorContains(t, err, "nothing is put away under the MRN")
	assert.Contains(t, must(putAwayAsked{id: orders, giveBack: true}), "Items: 1")
	assert.Contains(t, must(putAwayAsked{giveBack: true, pipeline: "warehouse"}), "Items: 3")
	_, err = run(putAwayAsked{giveBack: true, pipeline: "other"})
	require.ErrorContains(t, err, "nothing is put away that the pipeline other had sent")

	now := id("orders_v2")
	must(putAwayAsked{id: orders, giveBack: true, to: now})
	a, err := service.Get(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, "Refunds are left out", *a.UserDescription)
	_, err = run(putAwayAsked{id: sales, giveBack: true, to: "unheard of"})
	require.ErrorContains(t, err, "there is no asset with the ID unheard of")
	assert.Contains(t, must(putAwayAsked{id: sales, words: true}), "Refunds are left out", "it is still there")

	must(putAwayAsked{id: items, forget: true})
	for _, a := range []putAwayAsked{{id: items, forget: true}, {id: items, words: true}, {id: items, giveBack: true}, {id: items, giveBack: true, to: now}} {
		_, err := run(a)
		require.ErrorContains(t, err, "nothing is put away under the ID "+items)
	}

	for _, wrong := range []putAwayAsked{{words: true}, {forget: true}, {giveBack: true}, {id: "x", to: "y"}, {pipeline: "p"}, {id: "x", giveBack: true, pipeline: "p"}, {id: "x", words: true, forget: true}} {
		assert.Error(t, wrong.check(), "%+v", wrong)
	}
}
