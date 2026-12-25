// Takes the passwords of pasted connections out of a message, by where they stand and whatever word they are, before it leaves the browser. The server does the same for chats and the API by the same rules: internal/core/llm/logins.go. Its testdata/pasted_logins.json holds what both must do.

/** What stands where a password goes without being one. */
const MARK =
	/^(?:<.*>|\$?\{.*\}|\[.*\]|\$\(.*\)|\$\w+|%[a-z]|%\w+%|%3C.*%3E|[*•.…x_-]+|\*{3}.*\*{3}|(?:your|enter|insert|replace)(?:[_-]|pass)[a-z_-]*|null|none|undefined|redacted|hidden|masked|removed)$/i;
const CAPITALS = /^[A-Z_]*(?:PASSWORD|PASS|PWD|SECRET)[A-Z_]*$/;

/** A connection's password, as what stands before it, itself and what follows. */
const LOGINS = [
	// scheme://user:password@host
	/(\b[a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/\s:@"]*:)([^/\s@]+(?:@[^/\s@?]+)*)(@)/g,
	// Among the settings of an address
	/(:\/\/[^\s"'<>]*?[?&;](?:password|pwd)=)([^\s&;"']+)()/gi,
	// Go's MySQL driver
	/([^\s:@/"']+:)([^\s@/]+)(@(?:tcp|unix)\()/g,
	// The clients that take it behind a flag
	/(\b(?:redis-cli\b[^\n]*?\s(?:-a|--pass)|clickhouse[- ]client\b[^\n]*?\s--password|sqlcmd\b[^\n]*?\s-P|mongosh\b[^\n]*?\s(?:-p|--password))[ =]["']?)([^\s"']+)()/g,
	/(\b(?:mysql|mysqldump|mariadb)\b[^\n]*?\s(?:--password=["']?|-p["']?))([a-z]*[^a-z\s"'=][^\s"']*)()/g
];

/** A password among settings written as name=value, which are a connection's when one of the others is there too. */
const SETTING =
	/((?:^|[\s;,"'])(?:(?:[a-z]+_)*(?:PG)?(?:password|passwd|pwd)|REDISCLI_AUTH)=["']?)([^\s;,"'&]+)()/gi;
const CONNECTION =
	/(?:^|[\s;,"'(])(?:(?:[a-z]+_)*|PG)(?:host|hostaddr|server|data source|dbname|database|user id|uid|ssl)=|\b(?:psql|mysql|mariadb|redis-cli)\s+-/i;

/** A message without the passwords of the connections pasted into it. It goes by the forms people paste and does not find every password. */
export function withoutLogins(text: string): string {
	const without = (from: string, pattern: RegExp) =>
		from.replace(pattern, (all: string, before: string, password: string, after: string) =>
			MARK.test(password) || CAPITALS.test(password) ? all : `${before}…${after}`
		);
	const left = LOGINS.reduce(without, text);
	return CONNECTION.test(left) ? without(left, SETTING) : left;
}
