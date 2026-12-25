// Package sensitivity tells sensitive data from the rest, so Marmot can keep it on the language models that may have it. Every piece of text that enters a model's context says where it came from (Origin), and a Classifier says what that makes the context hold (Held). It only judges: which model may receive what is decided in modelconn. Nothing it returns repeats the data itself.
package sensitivity

import "context"

// Kind is where a piece of text that enters a model's context came from. The zero value is Untraced, so a piece nobody labelled counts as sensitive.
type Kind int

const (
	// Untraced is text Marmot cannot trace to the catalogue: a tool's output, a webhook's body, an alert, failure text written outside Marmot, text from people who are not linked, and anything unlabelled.
	Untraced Kind = iota
	// Marmot is Marmot's own words: prompts, tool definitions, bundled docs, notes to the model and fixed refusals.
	Marmot
	// Person is what the signed-in or linked person wrote to Marmot themselves, such as a chat message or an agent's saved instructions.
	Person
	// Catalog is what the catalogue says about assets: names, schemas, descriptions, tags, owners, lineage and glossary. It describes data and is not the data.
	Catalog
	// Rows is what a governed query returned.
	Rows
	// Knowledge is the text of a knowledge entry.
	Knowledge
	// Record is facts Marmot itself holds, or a plugin event carries as fields: runs, pipelines, people and settings.
	Record
	// Derived is text a model wrote in another context, or anything copied out of one.
	Derived
)

// Origin says where one piece of text came from, with what the code that fetched it knows about it. It never holds the text. Statement may hold values someone typed into a query, so an Origin is never logged.
type Origin struct {
	Kind Kind
	// MRNs are the assets behind Rows, the entry behind Knowledge, and for Catalog, where they decide nothing but in what Card made, the assets described.
	MRNs []string
	// Source, Statement and Columns are for Rows, as the query log recorded them: the source's name, the query and the result's column names. Card has a use of its own for Source and Columns.
	Source, Statement string
	Columns           []string
	// Fields are for Record: the name of every field sent, nested ones included.
	Fields []string
	// Address is set for text of any kind that holds a person's email address, which counts as untraced at least.
	Address bool
	// From is for Derived: what that other context held. For Untraced its Why alone is used, to say what the text is, such as "Used what Get logs on prod-k8s returned".
	From Held
	// Beside are the origins of what was put into the same text, such as what Marmot looked up to go with a query's result. Each is judged by itself, and the strictest answer is the text's.
	Beside []Origin
}

// Class is how sensitive what a context holds is. Anything but the values here, the empty string included, is read as Unknown.
type Class string

const (
	// Clean is a context whose every piece was shown not to be sensitive.
	Clean Class = "clean"
	// UntracedText is a context that holds text which cannot be traced to the catalogue. It counts as sensitive unless the instance allows what cannot be traced.
	UntracedText Class = "untraced"
	// Unknown is a context nobody recorded the state of, such as one stored before Marmot kept it. It may hold anything, rows of a tagged table included, so it counts as sensitive whatever the instance says of untraced text.
	Unknown Class = "unknown"
	// Sensitive is a context that holds sensitive data.
	Sensitive Class = "sensitive"
)

// Known returns c, or Unknown for a value that is not a class, so a class that was lost or misspelt is never taken for clean.
func (c Class) Known() Class {
	switch c {
	case Clean, UntracedText, Sensitive:
		return c
	}
	return Unknown
}

func (c Class) rank() int {
	switch c.Known() {
	case Clean:
		return 0
	case UntracedText:
		return 1
	case Sensitive:
		return 3
	}
	return 2
}

// Held is what a context holds, or what one piece adds to it. A conversation or a run stores it and hands it back when it goes on. It records what is there and not what a setting made of it, so a stricter setting applies to contexts that began under a looser one.
type Held struct {
	Class Class
	// Why is one line for the log and for people. It names what was read and never quotes it, such as "Read customers.email" or "Used what Get logs on prod-k8s returned".
	Why string
}

// With is what a context that holds h holds once o is added: the worse of the two, and never better than h.
func (h Held) With(o Held) Held {
	h.Class, o.Class = h.Class.Known(), o.Class.Known()
	if o.Class.rank() > h.Class.rank() {
		return o
	}
	return h
}

// Classifier says what a piece of text adds to the context it enters.
type Classifier interface {
	// Classify returns no error, because one could be ignored: when the catalogue cannot be read the answer is Sensitive and Why says so.
	Classify(ctx context.Context, o Origin) Held
}
