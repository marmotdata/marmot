// Takes the passwords of pasted connections out of a message, by where they stand and whatever word they are, before it leaves the browser. The server does the same for chats and the API by the same rules: internal/core/llm/logins.go. Its testdata/pasted_logins.json holds what both must do.

/** What stands where a password goes without being one. */
const MARK =
	/^(?:<.*>|\$?\{.*\}|\[.*\]|\$\(.*\)|\$\w+|%[a-z]|%\w+%|%3C.*%3E|[*•.…x_-]+|\*{3}.*\*{3}|(?:your|enter|insert|replace)(?:[_-]|pass)[a-z_-]*|null|none|undefined|redacted|hidden|masked|removed)$/i;
const CAPITALS = /^[A-Z_]*(?:PASSWORD|PASS|PWD|SECRET)[A-Z_]*$/;

/** The longest message the server takes. It refuses a longer one, and to look through that could take long. */
const MAX_MESSAGE = 8_000;

/** A value among settings that program text or SQL works out, and no password: a call, a variable or another column. A digit in it speaks for a password. */
const CODE =
	/^(?:[a-z_][a-z_.]*(?:[([]|\(\)[):]*)|n?(?:var)?char\w*\(\w*\)|[a-z_][a-z_.]*\.[a-z_]*(?:password|passwd|pwd|pass|pw|secret)\)*:?|[a-z_]*(?:password|passwd|pwd|pass|pw)\)+:?|none\)+:?|\$\(.*|`.*|\$?\{\{)$/i;

/** What stands behind a flag for a password and is none: what a shell works out, the ports of another command, -password and -port. */
const NO_FLAG = /^(?:\$\(.*|`.*|\$?\{\{|\d+:\d+|assword|ort)$/i;

/** An address with its password, as what stands before it, itself and what follows. So do the patterns below, by other ways to write a connection. */
const ADDRESSES = [
	// scheme://user:password@host
	/(\b[a-zA-Z][a-zA-Z0-9+.-]*:\/\/[^/\s:@"]*:)([^/\s@]+(?:@[^/\s@?]+)*)(@)/g,
	// Among the settings of an address
	/(:\/\/[^\s"'<>]*?[?&;](?:password|pwd)=)([^\s&;"']+)()/gi,
	// Go's MySQL driver
	/([^\s:@/"']+:)([^\s@/]+)(@(?:tcp|unix)\()/g
];

/** The clients that take it behind a flag. */
const FLAGS = [
	/(\b(?:redis-cli(?:\.exe)?["']?:?\s+(?:[^\s-][^\s]*\s+)?(?:-[^\n|;&]*?\s)??(?:-a|--pass)|clickhouse[- ]client\s+(?:[^\s-][^\s]*\s+)?(?:-[^\n|;&]*?\s)??--password|sqlcmd(?:\.exe)?["']?:?\s+(?:-[^\n|;&]*?\s)??-P|mongosh(?:\.exe)?["']?:?\s+(?:[^\s-][^\s]*\s+)?(?:-[^\n|;&]*?\s)??(?:-p|--password))[ =])("[^"\n]+"|'[^'\n]+'|["']?[^\s"']+)()/g,
	/(\b(?:(?:mysql|mariadb)(?:\.exe)?["']?:?\s+(?:[^\s-][^\s]*\s+)?|(?:mysqldump|mariadb-dump)(?:\.exe)?["']?:?\s+(?:[^\s-][^\s]*\s+){0,4})(?:-[^\n|;&]*?\s)??(?:--password=|-p))("[^"\n]+"|'[^'\n]+'|["']?[^\s"'=][^\s"']*)()/g
];

/** The names that only a connection's password has. */
const NAMES =
	/((?:^|[\s;,"'])(?:PGPASSWORD|MYSQL_PWD|REDISCLI_AUTH|(?:POSTGRES|MYSQL|MYSQL_ROOT|MARIADB|MARIADB_ROOT)_PASSWORD)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()/gi;

/** A password among settings written as name=value, which are a connection's when one of the others is there too. The same goes for the variables, written as NAME: value. */
const SETTING =
	/((?:^|[\s;,"'])(?:(?:[a-z0-9]+[_.])*(?:password|passwd|pwd)|(?:[a-z0-9]+_)+pass)=)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()/gi;
const CONNECTION =
	/(?:^|[\s;,"'(])(?:(?:[a-z0-9]+[_.])*|PG)(?:host|hostaddr|server|data source|dbname|database|db|user id|uid|ssl|url)=|\b(?:psql|mysql|mariadb|redis-cli)\s+-/i;
const VARIABLE =
	/((?:^|\s)(?:[A-Z0-9]+_)+(?:PASSWORD|PASS|PWD): +)("[^"\n]+"|'[^'\n]+'|["']?[^\s;,"'&]+)()/g;
const VARIABLES = /(?:^|\s)(?:[A-Z0-9]+_)+HOST: /;

/** Takes out what a pattern finds, unless it is a mark for a password or matches none. */
function without(text: string, pattern: RegExp, none?: RegExp): string {
	return text.replace(pattern, (all: string, before: string, found: string, behind: string) => {
		// In an address, where something follows, a quote is the password's own
		const [, quote = '', password = found, end = ''] = behind
			? []
			: (/^(["'])(.*?)(\1?)$/s.exec(found) ?? []);
		if (MARK.test(password) || CAPITALS.test(password) || none?.test(password)) return all;
		return `${before}${quote}…${end}${behind}`;
	});
}

/** A message without the passwords of the connections pasted into it. It goes by the forms people paste and does not find every password. */
export function withoutLogins(text: string): string {
	if (text.length > MAX_MESSAGE) return text;
	let left = ADDRESSES.reduce((all, pattern) => without(all, pattern), text);
	left = FLAGS.reduce((all, pattern) => without(all, pattern, NO_FLAG), left);
	left = without(left, NAMES, CODE);
	if (CONNECTION.test(left)) left = without(left, SETTING, CODE);
	return VARIABLES.test(left) ? without(left, VARIABLE, CODE) : left;
}
