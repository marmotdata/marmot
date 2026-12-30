package runs

import (
	"context"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/plugin"
)

// RunDocumentationSourcePrefix starts the source of every document a pipeline run stores. The documentation API refuses it for documents people write, so a run only ever replaces or deletes its own documents.
const RunDocumentationSourcePrefix = "run:"

// documentationSource is the source a run stores a document under: the pipeline and plugin it came from and the document's type. It leaves the owner out so that every owner of a pipeline keeps the same document, and the type is lower-cased as in the document's checkpoint key so that a checkpoint names its stored document.
func documentationSource(pipelineName, sourceName, docType string) string {
	return WriterKey(pipelineName, sourceName, "") + "|" + strings.ToLower(docType)
}

// parseDocumentationCheckpointKey splits a key from documentationCheckpointKey into the document's type and asset MRN.
func parseDocumentationCheckpointKey(key string) (docType, assetMRN string, ok bool) {
	rest, found := strings.CutPrefix(key, "documentation:")
	if !found {
		return "", "", false
	}
	docType, assetMRN, found = strings.Cut(rest, ":")
	return docType, assetMRN, found && assetMRN != ""
}

// openTexts takes the marks that a plugin sent of its texts out of the statistics and gives the assets they are about, by the MRN the run named them by.
func openTexts(stats []StatisticInput) ([]StatisticInput, map[string]bool) {
	open := map[string]bool{}
	kept := stats[:0:0]
	for _, stat := range stats {
		if stat.MetricName != assetdocs.OpenStatistic {
			kept = append(kept, stat)
		} else if stat.Value == 1 {
			open[stat.AssetMRN] = true
		}
	}
	return kept, open
}

// storeDocumentation writes the content of a document a run sent, and whether the run marked it as open. A mark opens only the text it came with, whoever sent it: somebody who may push a run could as well put those words in a description, which is read already, and opens nothing that another run stored. A created or updated document replaces the one stored, and an unchanged one is stored only if it is missing, which fills in documents that runs from before they were stored only checkpointed.
func (s *service) storeDocumentation(ctx context.Context, assetMRN, source, content, status string, open bool) error {
	if s.docStore == nil {
		return nil
	}
	switch status {
	case StatusCreated, StatusUpdated:
		return s.docStore.Upsert(ctx, assetMRN, source, content, open)
	case StatusUnchanged:
		return s.docStore.Confirm(ctx, assetMRN, source, content, open)
	}
	return nil
}

// closeKeptDocumentation closes a document that a run kept though it did not find it. A page that only some may see by now looks the same as one that could not be read, so nobody knows any more who may read it. The next run that finds it opens it again.
func (s *service) closeKeptDocumentation(ctx context.Context, run *plugin.Run, key string) {
	docType, assetMRN, ok := parseDocumentationCheckpointKey(key)
	if !ok || s.docStore == nil {
		return
	}
	if resolved, err := s.assetService.ResolveMRN(ctx, assetMRN); err == nil && resolved != "" {
		assetMRN = resolved
	}
	if err := s.docStore.Close(ctx, assetMRN, documentationSource(run.PipelineName, run.SourceName, docType)); err != nil {
		log.Error().Err(err).Str("run_id", run.RunID).Str("entity_mrn", key).Msg("Failed to close the text of a page the run did not find")
	}
}

// deleteCheckpointedDocumentation deletes the stored document a documentation checkpoint names and reports whether there was one. Only the document stored under the pipeline's own run source is touched, so a document a person wrote stays.
func (s *service) deleteCheckpointedDocumentation(ctx context.Context, pipelineName, sourceName, key string) (bool, error) {
	if s.docStore == nil {
		return false, nil
	}
	docType, assetMRN, ok := parseDocumentationCheckpointKey(key)
	if !ok {
		return false, nil
	}
	// The asset may have moved to another MRN since, and its documents with it.
	if resolved, err := s.assetService.ResolveMRN(ctx, assetMRN); err == nil && resolved != "" {
		assetMRN = resolved
	}
	return s.docStore.Delete(ctx, assetMRN, documentationSource(pipelineName, sourceName, docType))
}
