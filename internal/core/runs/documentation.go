package runs

import (
	"context"
	"strings"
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

// storeDocumentation writes the content of a document a run sent. A created or updated document replaces the one stored, and an unchanged one is stored only if it is missing, which fills in documents that runs from before they were stored only checkpointed and leaves the rest untouched.
func (s *service) storeDocumentation(ctx context.Context, assetMRN, source, content, status string) error {
	if s.docStore == nil {
		return nil
	}
	switch status {
	case StatusCreated, StatusUpdated:
		return s.docStore.Upsert(ctx, assetMRN, source, content)
	case StatusUnchanged:
		return s.docStore.Ensure(ctx, assetMRN, source, content)
	}
	return nil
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
