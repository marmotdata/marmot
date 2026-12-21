The Glossary file plugin imports a business glossary from files, so a catalog whose API Marmot does not read can still hand over its glossary as an export. It reads CSV and SKOS vocabularies in Turtle or N-Triples from a local file or folder, an http or https URL, an S3 prefix or a Git repository. Each term keeps its definition, its parent, its synonyms and tags, and records its owners in its metadata. Related terms are linked to each other both ways, and a term is linked to each asset it names by MRN once that asset is in the catalog. The plugin draws no lineage and catalogues no assets.

## Supported files

- **OpenMetadata glossary export.** The CSV that a glossary's Export action writes, with its `parent`, `name*`, `description`, `synonyms`, `relatedTerms`, `references`, `tags`, `reviewers`, `owner` and `glossaryStatus` columns. Terms are named by their OpenMetadata fully qualified name, such as `Business terms.Revenue`, as the OpenMetadata plugin names them, and the glossary becomes the term at the top.
- **DataHub CSV download.** The CSV DataHub downloads from a search filtered to glossary terms. It has no column for a term's place in the hierarchy, so these terms land at the top level, or under `glossary`. Rows for other kinds of entity are skipped.
- **Any other CSV**, with a header row of `name`, `definition`, `description`, `parent`, `synonyms`, `related_terms`, `tags`, `owners` and `assets`. Only `name` is required. `parent` and `related_terms` hold other terms' names, and `assets` holds MRNs or qualified names such as `analytics.marts.fct_orders`. Only MRNs are linked; a qualified name is kept in the term's metadata. A cell that holds a list separates its values with `;`. For an export with other headers, name them under `columns`.
- **SKOS.** Each concept is named by its `skos:prefLabel` in the chosen language. `skos:broader`, or `skos:narrower` from the other side, gives its parent, and a concept with neither sits under its concept scheme, which becomes a term. `skos:altLabel` gives synonyms, `skos:definition` the definition, `skos:scopeNote` the description and `skos:related` the related terms. A concept with more than one broader concept sits under the first by IRI, and the others are listed in its metadata.

RDF/XML is not read. Convert a vocabulary to Turtle first, for example with `riot --output=turtle vocabulary.rdf > vocabulary.ttl` from Apache Jena.

## Before you start

Whoever runs the plugin needs read access to the files. A URL is fetched without credentials and must answer with the file itself; redirects to another host are refused. A private Git repository needs a token or SSH key, and S3 needs `s3:GetObject` and `s3:ListBucket` on the prefix.

## Limits

A term name must be unique across every file a pipeline reads, and a malformed row fails the run with its file and line unless `lenient` is set. A related term or asset that Marmot doesn't hold is skipped, and links are only added, never removed. A term removed from the files is removed from Marmot on the next successful run, unless another pipeline also sends it or someone has edited it in Marmot.
