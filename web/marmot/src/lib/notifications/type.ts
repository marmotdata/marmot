import type { Notification } from '#lib/stores/notifications.ts';

/** The types the notification list draws: what the server sends, with a pipeline that failed or was cancelled apart from one that finished. */
const DRAWN = [
	'system',
	'schema_change',
	'asset_change',
	'team_invite',
	'mention',
	'job_complete',
	'job_failed',
	'job_cancelled',
	'upstream_schema_change',
	'downstream_schema_change',
	'lineage_change',
	'asset_deleted',
	'access_expiry'
] as const;

export type DrawnType = (typeof DRAWN)[number];

/** What a notification is drawn as, which sets its icon. A pipeline sends job_complete whether it failed, was cancelled or works again. */
export function drawnType(n: Pick<Notification, 'type' | 'data'>): DrawnType {
	if (n.type === 'job_complete') {
		if (n.data?.status === 'failed') return 'job_failed';
		if (n.data?.status === 'cancelled') return 'job_cancelled';
	}
	return DRAWN.find((type) => type === n.type) ?? 'system';
}
