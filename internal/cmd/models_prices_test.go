package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"

	marmot "github.com/marmotdata/marmot/sdk/go"
)

func TestAModelShowsThePriceThatCounts(t *testing.T) {
	var list marmot.ModelConnection
	assert.NoError(t, list.UnmarshalBinary([]byte(`{"default_prices":{"input_price_per_mtok":0.1,"output_price_per_mtok":0.5,"cached_input_price_per_mtok":0.01,"source":"list","read_on":"2026-12-23","long_prompt":{"above_tokens":100000,"input_times":5,"output_times":5}}}`)))
	assert.Equal(t, [][2]string{
		{"Input price", "0.1 (list price of 2026-12-23)"},
		{"Output price", "0.5 (list price of 2026-12-23)"},
		{"Cached input price", "0.01 (list price of 2026-12-23)"},
		{"Long prompts", "over 100000 tokens, 5 times the input and 5 times the output price"},
	}, modelPrices(&list))

	own := 2.0
	list.InputPricePerMtok, list.OutputPricePerMtok = &own, &own
	assert.Equal(t, [][2]string{{"Input price", "2"}, {"Output price", "2"}}, modelPrices(&list), "nothing of the list is mixed in")

	var local marmot.ModelConnection
	assert.NoError(t, local.UnmarshalBinary([]byte(`{"default_prices":{"input_price_per_mtok":0,"output_price_per_mtok":0,"source":"local"}}`)))
	assert.Equal(t, [][2]string{{"Input price", "0 (runs locally)"}, {"Output price", "0 (runs locally)"}}, modelPrices(&local))

	assert.Equal(t, [][2]string{{"Price", "unknown"}}, modelPrices(&marmot.ModelConnection{}))
}
