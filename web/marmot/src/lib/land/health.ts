import { m } from '#lib/paraglide/messages.js';
import { formatNumber, formatRelativeTime } from '../utils/format.ts';

/** What the connected sources say is wrong now, as far as Home tells of it. */
export interface HealthReport {
	state: 'wrong' | 'not_known' | 'nothing_reported' | 'not_read';
	/** When the source that was read longest ago was last read. */
	read_at?: string;
	total: number;
}

/** The line of the key about health. Nothing reported isn't a promise that all is well, and the land's own count of what is wrong needs no second one beside it. */
export function healthLine(report: HealthReport | null, counted: boolean): string | undefined {
	if (!report) return undefined;
	switch (report.state) {
		case 'not_read':
			return counted ? undefined : m.land_key_no_health();
		case 'not_known':
			return report.read_at
				? m.land_health_unknown_since({ when: formatRelativeTime(report.read_at) })
				: m.land_health_unknown();
		case 'nothing_reported':
			return m.land_health_nothing();
		case 'wrong':
			return counted
				? undefined
				: m.land_health_wrong({ count: report.total, formatted: formatNumber(report.total) });
	}
}
