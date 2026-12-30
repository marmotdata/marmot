/** The browser's time zone, such as Europe/London, or empty when it does not say. The server reads a time of day a person writes in it. */
export function timeZone(): string {
	try {
		return Intl.DateTimeFormat().resolvedOptions().timeZone ?? '';
	} catch {
		return '';
	}
}
