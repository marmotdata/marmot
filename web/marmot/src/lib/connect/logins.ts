// Takes the passwords of pasted connections out of a message, by where they stand and whatever word they are, before it leaves the browser. The server does the same for chats and the API by the same rules: internal/core/llm/logins.go. Its testdata/pasted_logins.json holds what both must do.

/** What stands where a password goes without being one. */
const MARK =
	/^(?:<.*>|\$?\{.*\}|\[.*\]|\$\(.*\)|\$\w+|%[a-z]|%\w+%|%3C.*%3E|[*•.…x_-]+|\*{3}.*\*{3}|(?:your|enter|insert|replace)(?:[_-]|pass)[a-z_-]*|null|none|undefined|redacted|hidden|masked|removed)$/i;
const CAPITALS = /^[A-Z_]*(?:PASSWORD|PASS|PWD|SECRET)[A-Z_]*$/;

/** A value that program text or SQL works out, and no password: a call, a variable, another column. The last three follow a -p that is none: ports, -password and -port. */
const CODE =
	/^(?:[a-z_][\w.]*(?:[([]|\(\)[):]*)|n?(?:var)?char\w*\(\w*\)|[a-z_][\w.]*\.\w*(?:pass|pwd|pw|secret)\w*[):]*|\w*(?:pass|pwd|pw)\w*\)+:?|none\)+:?|\$\(.*|`.*|\$?\{\{.*|\d+:\d+|assword|ort)$/i;

/** A connection's password, as what stands before it, itself and what follows. */
const LOGINS = [
	// scheme://user:password@host
	/(\b[a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/\s:@"]*:)([^/\s@]+(?:@[^/\s@?]+)*)(@)/g,
	// Among the settings of an address
	/(:\/\/[^\s"'<>]*?[?&;](?:password|pwd)=)([^\s&;"']+)()/gi,
	// Go's MySQL driver
	/([^\s:@/"']+:)([^\s@/]+)(@(?:tcp|unix)\()/g,
	// The clients that take it behind a flag
	/(\b(?:redis-cli\s+(?:[^\s-][^\s]*\s+)?(?:-[^\n|;&]*?\s)??(?:-a|--pass)|clickhouse[- ]client\s+(?:-[^\n|;&]*?\s)??--password|sqlcmd\s+(?:-[^\n|;&]*?\s)??-P|mongosh\s+(?:[^\s-][^\s]*\s+)?(?:-[^\n|;&]*?\s)??(?:-p|--password))[ =])("[^"\n]+"|'[^'\n]+'|["']?[^\s"']+)()/g,
	/(\b(?:mysql|mysqldump|mariadb)\s+(?:[^\s-][^\s]*\s+)?(?:-[^\n|;&]*?\s)??(?:--password=|-p))("[^"\n]+"|'[^'\n]+'|["']?[^\s"'=][^\s"']*)()/g,
	// The names that only a connection's password has
	/((?:^|[\s;,"'])(?:PGPASSWORD|MYSQL_PWD|REDISCLI_AUTH|(?:POSTGRES|MYSQL|MYSQL_ROOT|MARIADB|MARIADB_ROOT)_PASSWORD)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()/g
];

/** A password among settings written as name=value, which are a connection's when one of the others is there too. The same goes for the variables, written as NAME: value. */
const SETTING =
	/((?:^|[\s;,"'])(?:(?:[a-z0-9]+[_.])*(?:password|passwd|pwd)|(?:[a-z0-9]+_)+pass)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()/gi;
const CONNECTION =
	/(?:^|[\s;,"'(])(?:(?:[a-z0-9]+[_.])*|PG)(?:host|hostaddr|server|data source|dbname|database|db|user id|uid|ssl|url)=|\b(?:psql|mysql|mariadb|redis-cli)\s+-/i;
const VARIABLE =
	/((?:^|\s)(?:[A-Z0-9]+_)+(?:PASSWORD|PASS|PWD): +)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()/g;
const VARIABLES = /(?:^|\s)(?:[A-Z0-9]+_)+HOST: /;

function without(text: string, pattern: RegExp): string {
	return text.replace(pattern, (all: string, before: string, found: string, behind: string) => {
		// In an address, where something follows, a quote is the password's own
		const [, quote = '', password = found, end = ''] = behind
			? []
			: (/^(["'])(.*?)(\1?)$/s.exec(found) ?? []);
		if (MARK.test(password) || CAPITALS.test(password) || (!behind && CODE.test(password)))
			return all;
		return `${before}${quote}…${end}${behind}`;
	});
}

/** A message without the passwords of the connections pasted into it. It goes by the forms people paste and does not find every password. */
export function withoutLogins(text: string): string {
	let left = LOGINS.reduce(without, text);
	if (CONNECTION.test(left)) left = without(left, SETTING);
	return VARIABLES.test(left) ? without(left, VARIABLE) : left;
}
