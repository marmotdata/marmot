import { resolve } from '$app/paths';

/** The query audit entry for one governed query. Empty when the run recorded no query id. */
export function queryAuditHref(queryId: string | undefined): string {
	return queryId ? `${resolve('/query-audit')}?id=${encodeURIComponent(queryId)}` : '';
}

/** The page that shows one proposed change and takes a decision on it. */
export function changeHref(changeId: string): string {
	return `${resolve('/')}actions/${encodeURIComponent(changeId)}`;
}

/** Where a pipeline's tools and events are switched on: its own page, or the list when only its name is known. */
export function pipelineHref(pipelineId: string | undefined): string {
	return pipelineId ? resolve('/runs/[id]', { id: pipelineId }) : resolve('/runs');
}
