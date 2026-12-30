package origin

// PageKey is where the metadata of a tool's answer to the assistant holds a Page. Nothing the catalogue holds writes there.
const PageKey = "marmotdata.io/page"

// Page is a page of Marmot where the person can put right what stopped a call, which the assistant shows as a button.
type Page struct {
	Path  string `json:"path"`
	Label string `json:"label"`
}
