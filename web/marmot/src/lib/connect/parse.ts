// Takes a pasted connection apart in the browser, so that its password never leaves it. It reads three whole forms and nothing else: one address with its login inside, one client's command and one block of settings. Every part must be one it knows, because a password beside the wrong host is worse than a paste not understood.
import type { ConfigObject, ConfigValue } from '#components/runs/pipeline.ts';

export interface Pasted {
	/** The id of the plugin that reads this source. */
	plugin: string;
	/** The settings the text states, its password among them. */
	config: ConfigObject;
	/** Where the password goes, shown beside it. */
	place: string;
	/** The text with the password taken out, for the conversation. */
	text: string;
	/** The password, also as it was written there, to know it again. */
	secrets: string[];
}

/** The longest text looked at. */
export const MAX_LENGTH = 4_096;

type Part = 'host' | 'port' | 'user' | 'password' | 'database' | 'tls' | 'binding';
type Parts = Partial<Record<Part, string>>;

interface Login {
	plugin: string;
	/** The scheme of its address, or empty. */
	scheme: string;
	host: string;
	port?: number;
	user?: string;
	password: string;
	database?: string;
	/** Whether to encrypt, when the text says so. */
	tls?: string;
	/** Whether it also wants the server to prove itself, in a way that no setting of a plugin has. */
	proof?: boolean;
	authSource?: string;
	/** The address as it was written, when only that can say where the servers are. */
	uri?: string;
}

const SCHEMES = new Map([
	['postgres', 'postgresql'],
	['postgresql', 'postgresql'],
	['timescaledb', 'timescale'],
	['cockroachdb', 'cockroachdb'],
	['mysql', 'mysql'],
	['mariadb', 'mariadb'],
	['mongodb', 'mongodb'],
	['mongodb+srv', 'mongodb'],
	['redis', 'redis'],
	['rediss', 'redis'],
	['clickhouse', 'clickhouse'],
	['clickhouses', 'clickhouse'],
	['ch', 'clickhouse'],
	['sqlserver', 'mssql'],
	['mssql', 'mssql']
]);

/** Services that answer to PostgreSQL's address and have a plugin of their own. Redshift takes no password. */
const SERVICES: [RegExp, string | null][] = [
	[/\.(timescale\.com|tsdb\.cloud)$/i, 'timescale'],
	[/\.cockroachlabs\.cloud$/i, 'cockroachdb'],
	[/\.redshift(-serverless)?\.amazonaws\.com(\.cn)?$/i, null]
];

/** The driver that Python's addresses name behind the kind. */
const DRIVER =
	/\+(pyodbc|pymssql|psycopg2?|asyncpg|pg8000|pymysql|mysqldb|mysqlconnector|aiomysql|mariadbconnector)$/;
const LABEL = '[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?';
const HOST = new RegExp(`^${LABEL}(?:\\.${LABEL}){0,10}$`, 'i');
const NAME = /^[\p{L}\p{N}_][\p{L}\p{N}_$.-]{0,127}$/u;
const USER = /^[\p{L}\p{N}_][\p{L}\p{N}_$.@+\\-]{0,127}$/u;

const TLS = ['sslmode', 'ssl-mode', 'ssl_mode', 'ssl', 'tls', 'usessl', 'secure', 'sslaccept'];
/** Settings of an address that name no other server and hold no secret. With any other it says more than is understood here. */
const HARMLESS = new Set([
	...TLS,
	'encrypt',
	'trustservercertificate',
	'driver',
	'sslrootcert',
	'channel_binding',
	...'application_name appname connect_timeout connecttimeoutms maxidletimems retrywrites w replicaset directconnection authsource authmechanism readpreference schema pgbouncer connection_limit pool_timeout charset parsetime loc servertimezone allowpublickeyretrieval'.split(
		' '
	)
]);

/** A port, undefined without one and null when it is none. */
function portOf(text: string | undefined): number | undefined | null {
	if (text === undefined) return undefined;
	const port = Number(text);
	return /^\d{1,5}$/.test(text) && port > 0 && port < 65536 ? port : null;
}

/** A text without its escapes, or null when only some of its percent signs are part of one. */
function decoded(text: string): string | null {
	try {
		return decodeURIComponent(text);
	} catch {
		return /%[0-9a-f]{2}/i.test(text) ? null : text;
	}
}

/** A sign that ends a password and may as well be the sentence's own, or what a chat puts around code. */
const LOOSE_END = /[^\p{L}\p{N}$#%&@+=^/]$/u;

/** Whether a password only marks where one goes, or is one that pages of documentation use. */
const isExample = (password: string) =>
	/^\$?[A-Z_]*(PASSWORD|PASS|PWD|SECRET)[A-Z_]*$|^\$[A-Z_]+$/.test(password) ||
	/^[<[{(].*[>\]})]$|\$\{|^\$[a-z_]*(pass|pwd|_pw|secret|token)[a-z_]*$|^%[a-z_]*%?[a-z]?$|^[*•.…x_-]+$|^process\.env\.|^(your|enter|insert|replace)([_ -]|strong|pass)|[_-]here$|^(null|none|undefined|redacted|hidden|masked|removed|todo|foo|bar)$/i.test(
		password
	) ||
	/^((my|your|the|a|db|some|user|super|new|strong|mysql|postgres|redis|root|admin)[ _-]?){0,3}(secret[ _-]?)?(passw[o0]rd|passwd|pass|pwd|pw|secret|changeme|change[ _-]me|example)([ _-]?(here|123|1234|1))?$/i.test(
		password
	);

/** Whether a host only marks where one goes. */
const isExampleHost = (host: string) =>
	/^((my|your|the|db|some)?[ _-]?(host|hostname|server|servername|endpoint|address)|(host|server)_name)$|^your|(^|\.)x{3,}(\.|$)|(^|\.)example(\.(com|org|net))?$/i.test(
		host
	);

/** Words for a password in the languages people write in. */
const PASSWORDS =
	/pass|pwd|\bpw\b|secret|token|key|auth|cred|\bpin\b|kennw|codewort|clave|contrase|segreto|senha|palavra|motdep|mot de|wachtw|lösen|losen|kodeord|adgang|salasana|has[lł]|hesl|jels|parol|пар|секрет|şifre|sifre|密[码碼]|口令|暗証|パス|비밀|암호|סיסמ|كلمة|सवर्ड/iu;

/** Words that ask for encryption or for certificates to be checked. The form would not show that they were missed. */
const ENCRYPTION =
	/tls|ssl|encr[iy]p|s[eé]cur|segur|sicher|verschl|cert|zertif|https|plain ?text|the clear|clear ?text|unprotect|protected|\bsafe|identity|sûr|veilig|prüf|sch[uü]tz|protég|proteg|verif|valida|cifr|chiffr|cr[iy]pt|critt|versleut|beveil|szyfr|шифр|защищ|加密|暗号|安全|보안|مشفر/i;

/** Whether words beside a connection hold nothing that may be another setting or secret, or the rest of a password. They stay in the conversation, so a sign inside a word, or a colon with more behind it, is too much already. */
const isProse = (words: string) => {
	const plain = words.replace(/\b([a-z]+n|let|it|that|don)['’][a-z]{1,2}\b/gi, '');
	return (
		!/:\/\/|[@=+\\"'`]|\p{N}|[:：]\s*[^\s:：]|\p{L}[^\p{L}\s.,'’-]+\p{L}/u.test(plain) &&
		// A sign by itself or a word in brackets may join a user to a password
		!/\p{L}\s+[^\p{L}\p{N}\s]+\s+\p{L}|\(\s*\p{L}+\s*\)|\p{L}\s*[→⇒»|]/u.test(plain) &&
		!ENCRYPTION.test(plain) &&
		!/code ?word|magic|\blogins?\b|\b(log|sign)(ged|ed)? in (with|as|using)\b/i.test(plain) &&
		!/\bCA\b/.test(plain) &&
		!PASSWORDS.test(plain)
	);
};

function readAddress(text: string): Pasted | null {
	const from = /(?:jdbc:)?([a-z][a-z0-9+]{1,29}):\/\/[^\s"'`<>]*/i.exec(text);
	const plugin = SCHEMES.get(from?.[1].toLowerCase().replace(DRIVER, '') ?? '');
	if (!from || !plugin) return null;
	const before = text.slice(0, from.index);
	const after = text.slice(from.index + from[0].length);
	if (!/(^|[\s"'`=(:])$/.test(before) || from[0].includes('\\')) return null;
	const quote = /["'`]$/.exec(before)?.[0];
	if (
		quote
			? !/^["'`]([\s,;.!?)]|$)/.test(after) || after[0] !== quote
			: !/^(\s+\p{L}|$)/u.test(after)
	)
		return null;
	const naming = /(?:^|\s)(?:([A-Za-z_.]{1,60})[ \t]?([=:])[ \t]?)?(\w{1,60}\()?["'`]?$/;
	const [, name, sign] = naming.exec(before) ?? [];
	if (ENCRYPTION.test(before)) return null;
	if (
		sign === '=' &&
		!/ur[il]|dsn|conn|data|db|engine|addr|link|string|source|sql|redis|mongo|postgres|pg|house/i.test(
			name
		)
	)
		return null;
	if (
		!isProse(before.replace(naming, '').replace(/["'`]$/, '')) ||
		!isProse(quote ? after.slice(1) : after)
	)
		return null;

	const address = quote ? from[0] : from[0].replace(/[.,;:!?)\]。，；！？）]+$/, '');
	const parts =
		/^(?:jdbc:)?([a-z0-9+]+):\/\/(?:([^:@/?#;]*):([^@/?#;]*)@)?([^@/?#;]+)(?:\/([^@/?#;]*))?(?:\?([^@?#;]*))?$/i.exec(
			address
		);
	if (!parts) return null;
	const [, written, , , servers, path = '', query = ''] = parts;
	const scheme = written.toLowerCase();
	// There it is the instance and not the database
	if (scheme === 'sqlserver' && path) return null;

	const params = new Map<string, string>();
	for (const pair of query.split('&').filter(Boolean)) {
		const at = pair === 'secure' ? pair.length : pair.indexOf('=');
		const key = pair.slice(0, at).toLowerCase();
		if (at < 1 || params.has(key)) return null;
		if (
			!HARMLESS.has(key) &&
			key !== 'user' &&
			key !== 'password' &&
			!(plugin === 'mssql' && key === 'database')
		)
			return null;
		params.set(key, pair.slice(at + 1) || (key === 'secure' ? 'true' : ''));
	}
	// A blank may stand in the middle of a host. Behind its port or path it is over
	if (!quote && after && !/[:,]\d+$/.test(servers) && !path && !query) return null;
	const inQuery = params.has('user') || params.has('password');
	// The words behind it, or the dot that ended the sentence, may be the password's own
	if (inQuery && (parts[3] !== undefined || (!quote && (after || address !== from[0]))))
		return null;
	const user = inQuery ? params.get('user') : parts[2];
	const secret = inQuery ? params.get('password') : parts[3];
	if (!secret || (inQuery && !quote && LOOSE_END.test(secret) && address.endsWith(secret)))
		return null;

	const hosts = servers.split(',').map((server) => {
		const [, host = '', port] = /^([^:]*)(?::(.*))?$/.exec(server) ?? [];
		return { host, port: portOf(port) };
	});
	const several = hosts.length > 1 || scheme === 'mongodb+srv';
	if (several && (plugin !== 'mongodb' || inQuery)) return null;
	const database = decoded(path || (params.get('database') ?? ''));
	const who = decoded(user ?? '');
	const password = decoded(secret);
	if (database === null || who === null || password === null) return null;
	if (database && !NAME.test(database)) return null;
	// Words of a language that puts no blank between them would run on into the name
	if (!quote && /[^!-~]/.test(path + query)) return null;
	// A database seldom ends in one of these or has a dot, and the next sentence may
	if (!quote && !query && /[-_]$|\.|[a-z]-\p{Lu}/u.test(path)) return null;
	const stated = [...new Set(['encrypt', ...TLS])].flatMap((key) => params.get(key) ?? []);
	if (stated.length > 1) return null;
	// The certificates of the system are what a plugin checks against, and those of a file are not
	const root = params.get('sslrootcert');
	if (root && (root !== 'system' || !/^(verify-full)?$/.test(stated[0] ?? ''))) return null;

	return paste(
		{
			plugin,
			scheme,
			user: who || undefined,
			password,
			database: database || undefined,
			tls: root ? 'verify-full' : stated[0],
			proof: params.get('channel_binding') === 'require',
			authSource: params.get('authsource'),
			uri: several ? address : undefined,
			host: hosts[0].host
		},
		hosts,
		text,
		secret
	);
}

/** Splits a command as a shell would, or gives nothing when it holds more than plain words and quotes. */
function wordsOf(line: string): string[] | null {
	const words: string[] = [];
	let rest = line;
	while (rest) {
		const word = /^(?:[^\s"'\\;|&<>$`()#*]|"[^"\\$`]*"|'[^']*')+(?=\s|$)/.exec(rest)?.[0];
		// A sign at the end belongs to the sentence around it, or to a value that was cut
		if (!word || /[.,:;!?]$|[^ -~\p{L}\p{N}]$/u.test(word)) return null;
		words.push(word.replace(/"([^"]*)"|'([^']*)'/g, (_, a, b) => a ?? b));
		rest = rest.slice(word.length).trimStart();
	}
	return words;
}

interface Client {
	plugin: string;
	/** Flags with a value, by the setting they give. */
	flags: Record<string, Part>;
	/** Flags on their own that say to encrypt. */
	encrypts?: string[];
	/** The variable that holds the password. */
	variable?: string;
	/** Whether the last word may name the database. */
	database?: boolean;
}

const MYSQL: Client = {
	plugin: 'mysql',
	variable: 'MYSQL_PWD',
	flags: {
		'-h': 'host',
		'--host': 'host',
		'-P': 'port',
		'--port': 'port',
		'-u': 'user',
		'--user': 'user',
		'-D': 'database',
		'--database': 'database'
	},
	database: true
};

const CLIENTS = new Map<string, Client>([
	[
		'psql',
		{
			plugin: 'postgresql',
			variable: 'PGPASSWORD',
			flags: {
				'-h': 'host',
				'--host': 'host',
				'-p': 'port',
				'--port': 'port',
				'-U': 'user',
				'--username': 'user',
				'-d': 'database',
				'--dbname': 'database'
			},
			database: true
		}
	],
	['mysql', MYSQL],
	['mariadb', { ...MYSQL, plugin: 'mariadb' }],
	[
		'redis-cli',
		{
			plugin: 'redis',
			variable: 'REDISCLI_AUTH',
			flags: {
				'-h': 'host',
				'-p': 'port',
				'-a': 'password',
				'--pass': 'password',
				'--user': 'user'
			},
			encrypts: ['--tls']
		}
	],
	[
		'clickhouse-client',
		{
			plugin: 'clickhouse',
			flags: {
				'-h': 'host',
				'--host': 'host',
				'--port': 'port',
				'-u': 'user',
				'--user': 'user',
				'--password': 'password',
				'-d': 'database',
				'--database': 'database'
			},
			encrypts: ['--secure', '-s']
		}
	],
	[
		'sqlcmd',
		{ plugin: 'mssql', flags: { '-S': 'host', '-U': 'user', '-P': 'password', '-d': 'database' } }
	]
]);

function readCommand(line: string): Pasted | null {
	const words = /[\r\n]/.test(line)
		? null
		: wordsOf(line.replace(/^\$ /, '').replace(/^clickhouse client(?= )/, 'clickhouse-client'));
	const variable = /^([A-Z_]+)=(.+)$/.exec(words?.[0] ?? '');
	const [name = '', ...rest] = words?.slice(variable ? 1 : 0) ?? [];
	const client = CLIENTS.get(name);
	if (!client || (variable && variable[1] !== client.variable)) return null;

	const given: Parts = variable ? { password: variable[2] } : {};
	/** Takes a part once. A value like a flag means that the flag before it had none. */
	const take = (part: Part | undefined, value: string | undefined): boolean => {
		if (!part || !value || given[part] !== undefined || value.startsWith('-')) return false;
		given[part] = value;
		return true;
	};
	for (let i = 0; i < rest.length; i++) {
		const word = rest[i];
		const [, long, value] = /^(--[a-z]+)=(.*)$/.exec(word) ?? [];
		const flag = long ?? word;
		// The MySQL client takes a password only from the same word, and a word like -password is seldom meant as one
		const secret =
			client.variable === MYSQL.variable
				? /^(?:--password=|-p(?![a-z]+(?:=|$)))(.{4,})$/.exec(word)?.[1]
				: undefined;
		if (secret) {
			if (!take('password', secret)) return null;
		} else if (client.encrypts?.includes(word)) given.tls = 'true';
		else if (Object.hasOwn(client.flags, flag)) {
			if (!take(client.flags[flag], long ? value : rest[++i])) return null;
		} else if (!client.database || i !== rest.length - 1 || !take('database', word)) return null;
	}
	return settle(client.plugin, given, line);
}

/** The setting each name gives, without what stands before it in a .env file. */
const NAMES = new Map<string, Part>([
	['host', 'host'],
	['port', 'port'],
	['user', 'user'],
	['username', 'user'],
	['password', 'password'],
	['database', 'database'],
	['dbname', 'database'],
	['db', 'database'],
	['name', 'database'],
	['sslmode', 'tls'],
	['channel_binding', 'binding']
]);

/** What names in a .env file begin with. DB_ says no kind, so there DB_CONNECTION or the port has to. */
const KINDS = new Map([
	['pg', 'postgresql'],
	['pgsql', 'postgresql'],
	['postgres', 'postgresql'],
	['postgresql', 'postgresql'],
	['mysql', 'mysql'],
	['mariadb', 'mariadb'],
	['mssql', 'mssql'],
	['sqlsrv', 'mssql'],
	['mongo', 'mongodb'],
	['mongodb', 'mongodb'],
	['redis', 'redis'],
	['clickhouse', 'clickhouse']
]);

const PORTS = new Map([
	['5432', 'postgresql'],
	['3306', 'mysql'],
	['1433', 'mssql'],
	['27017', 'mongodb'],
	['6379', 'redis']
]);

/** Reads the lines of a .env file that hold one source and nothing else. */
function readEnv(text: string): Pasted | null {
	const given: Parts = {};
	let prefix: string | undefined;
	let kind: string | undefined;
	for (const line of text.split(/\r?\n/)) {
		if (!line.trim()) continue;
		if (line.startsWith('#')) {
			if (!isProse(line)) return null;
			continue;
		}
		const [, name, double, single, plain] =
			/^(?:export )?([A-Z][A-Z_]*)(?:=|: )(?:"([^"\\$]*)"|'([^']*)'|([^\s"'`#\\]+))[ \t]*$/.exec(
				line
			) ?? [];
		const value = double ?? single ?? plain;
		if (plain && /[.,;]$|[^ -~\p{L}\p{N}]$/u.test(plain)) return null;
		const [, begins, ends] = /^(PG|[A-Z]+_)([A-Z]+)$/.exec(name ?? '') ?? [];
		if (!value || !begins || begins !== (prefix ??= begins)) return null;
		if (begins === 'DB_' && ends === 'CONNECTION') {
			kind = KINDS.get(value);
			if (!kind) return null;
			continue;
		}
		const part = NAMES.get(ends.toLowerCase());
		if (!part || given[part] !== undefined) return null;
		given[part] = value;
	}
	const word = prefix?.replace('_', '').toLowerCase() ?? '';
	const plugin = word === 'db' ? (kind ?? PORTS.get(given.port ?? '')) : KINDS.get(word);
	return plugin ? settle(plugin, given, text) : null;
}

/** Reads host=… user=… as PostgreSQL's own library does. */
function readLibpq(line: string): Pasted | null {
	const given: Parts = {};
	const names = new Set<string>();
	for (const pair of line.split(/[ \t]+/)) {
		const [, name, value] = /^([a-z_]+)=([^\s"'\\]+)$/.exec(pair) ?? [];
		if (!name || /[,;]$/.test(value)) return null;
		names.add(name);
		if (['connect_timeout', 'application_name'].includes(name)) continue;
		const part = NAMES.get(name);
		if (!part || given[part] !== undefined) return null;
		given[part] = value;
	}
	// The name dbname is this library's alone
	return names.has('dbname') ? settle('postgresql', given, line) : null;
}

const ADO = new Map<string, Part | undefined>([
	['server', 'host'],
	['host', 'host'],
	['data source', 'host'],
	['port', 'port'],
	['initial catalog', 'database'],
	['database', 'database'],
	['databasename', 'database'],
	['user id', 'user'],
	['username', 'user'],
	['uid', 'user'],
	['user', 'user'],
	['password', 'password'],
	['pwd', 'password'],
	['encrypt', 'tls'],
	['ssl mode', 'tls'],
	['sslmode', 'tls'],
	['persist security info', undefined],
	['multipleactiveresultsets', undefined],
	['trustservercertificate', undefined],
	['trust server certificate', undefined],
	['hostnameincertificate', undefined],
	['application name', undefined],
	['logintimeout', undefined],
	['connection timeout', undefined],
	['connect timeout', undefined]
]);

/** Whose driver writes these names. The names two of them share say nothing. */
function driverOf(names: Set<string>, port?: string): string | null {
	const has = (...any: string[]) => any.some((name) => names.has(name));
	if (
		has(
			'initial catalog',
			'databasename',
			'encrypt',
			'trustservercertificate',
			'multipleactiveresultsets'
		)
	)
		return has('host', 'port', 'username', 'ssl mode', 'sslmode') ? null : 'mssql';
	if (has('host') && has('username'))
		return has('server', 'data source', 'uid', 'pwd') || (port ?? '5432') !== '5432'
			? null
			: 'postgresql';
	return has('server') && has('port') && has('uid') && has('pwd') ? 'mysql' : null;
}

/** Reads Server=…;User ID=…;Password=… */
function readADO(line: string, text = line, java = false): Pasted | null {
	const given: Parts = {};
	const names = new Set<string>();
	const own = line.replace(/^Driver=\{ODBC Driver \d+ for SQL Server\};/i, '');
	if (own !== line) java = true;
	for (const pair of own.replace(/;$/, '').split(';')) {
		const [, name, value] = /^ ?([A-Za-z][A-Za-z ]*)=([^"'{}\r\n]+)$/.exec(pair) ?? [];
		const key = name?.toLowerCase() ?? '';
		if (!ADO.has(key) || names.has(key)) return null;
		names.add(key);
		const part = ADO.get(key);
		// A value with a blank may hold the words after it
		if (key === 'application name' ? !isProse(value) : /\s/.test(value)) return null;
		if (!part) continue;
		if (given[part] !== undefined) return null;
		given[part] = value;
	}
	const plugin = java ? 'mssql' : driverOf(names, given.port);
	// Whether that checks the certificate differs between versions of the driver
	if (plugin !== 'mssql' && /trust ?server ?certificate/i.test(line)) return null;
	return plugin ? settle(plugin, given, text) : null;
}

/** Reads the address of Go's MySQL driver, user:password@tcp(host:port)/database. */
function readGo(line: string): Pasted | null {
	const [, user, password, host, port, database, query = ''] =
		/^([^\s:@/]+):([^\s@/]+)@tcp\(([^\s:()]+)(?::(\d+))?\)\/([\w-]*)(?:\?([\w=&%-]*))?$/.exec(
			line
		) ?? [];
	const params = new URLSearchParams(query);
	const some = [...params.keys()].some((key) => !HARMLESS.has(key.toLowerCase()));
	if (!password || some || params.getAll('tls').length > 1) return null;
	const tls = params.get('tls') ?? undefined;
	return settle(
		'mysql',
		{ user, password, host, port, database: database || undefined, tls },
		line
	);
}

/** Reads the string Azure gives for its Redis, host:6380,password=…,ssl=True */
function readAzureRedis(line: string): Pasted | null {
	const [, host, port, password, tls] =
		/^([\w.-]+):(\d+),password=([^\s,]+),ssl=(true|false)(?:,abortConnect=(?:true|false))?$/i.exec(
			line
		) ?? [];
	return password ? settle('redis', { host, port, password, tls }, line) : null;
}

/** Puts together the parts that stood apart in a text. */
function settle(plugin: string, given: Parts, text: string): Pasted | null {
	let { host = '', port } = given;
	if (plugin === 'mssql') {
		const [, name = '', own] = /^(?:tcp:)?([^,]*)(?:,(.*))?$/.exec(host) ?? [];
		if (own !== undefined && port !== undefined) return null;
		host = name;
		port ??= own;
	}
	const { user, password = '', database, tls, binding } = given;
	if (!password || (database && !NAME.test(database))) return null;
	if (LOOSE_END.test(password) && text.trimEnd().endsWith(password)) return null;
	return paste(
		{ plugin, scheme: '', host, user, password, database, tls, proof: binding === 'require' },
		[{ host, port: portOf(port) }],
		text,
		password
	);
}

/** Checks a login, gives its settings and takes the password, as it is written there, out of the text. */
function paste(
	login: Login,
	hosts: { host: string; port?: number | null }[],
	text: string,
	written: string
): Pasted | null {
	const { user, password } = login;
	if (login.plugin === 'postgresql') {
		const service = SERVICES.find(([name]) => name.test(login.host));
		if (!service && hosts[0].port === 26257) login = { ...login, plugin: 'cockroachdb' };
		if (service) {
			if (!service[1]) return null;
			login = { ...login, plugin: service[1] };
		}
	}
	for (const { host, port } of hosts)
		if (port === null || !HOST.test(host) || isExampleHost(host)) return null;
	const asked = encryptionOf(login);
	if ((login.tls !== undefined && !asked) || (login.proof && asked === 'off')) return null;
	if (isExample(password) || /\p{C}/u.test(password) || (user && !USER.test(user))) return null;
	const [before, after, ...more] = text.split(written);
	// A password that also stands elsewhere, such as in the user's name, cannot be taken out for certain
	if (after === undefined || more.length || (before + after).includes(password)) return null;
	return {
		plugin: login.plugin,
		config: settingsOf({ ...login, port: hosts[0].port ?? undefined }),
		place: hosts.map(({ host, port }) => (port ? `${host}:${port}` : host)).join(', '),
		text: `${before}…${after}`,
		secrets: [...new Set([password, written])]
	};
}

/** Whether a host is on this machine or a private network, where databases seldom have a certificate. */
const isPrivate = (host: string) =>
	!host.includes('.') ||
	/\.(local|localhost|internal|intranet|lan|home|corp|test|svc)$/i.test(host) ||
	/^(127|10)(\.\d+){3}$|^192\.168(\.\d+){2}$|^172\.(1[6-9]|2\d|3[01])(\.\d+){2}$/.test(host);

/** What a text says about encryption: none, some where the server has it, always, or always with the certificate checked. Undefined when it says something else, which nobody may take for less than it asks. */
function encryptionOf(login: Login): 'off' | 'maybe' | 'on' | 'checked' | undefined {
	const mode = login.tls?.toLowerCase().replace('_', '-') ?? '';
	if (/^disabled?$/.test(mode)) return 'off';
	// SQL Server's drivers still encrypt the login then, or do more than its plugin can when they are strict
	if (login.plugin === 'mssql' && /^(false|0|no|off|optional|strict)$/.test(mode)) return undefined;
	if (/^(false|0|no|off)$/.test(mode)) return 'off';
	if (mode === 'optional') return 'maybe';
	if (/^(preferr?(ed)?|allow)$/.test(mode)) return 'maybe';
	if (/^(verify-(ca|full|identity)|strict)$/.test(mode)) return 'checked';
	if (/^(required?|mandatory|skip-verify)$/.test(mode)) return 'on';
	// Drivers for MySQL and PostgreSQL check the certificate when they are told no more than this
	if (/^(true|1|yes)$/.test(mode))
		return /^(mysql|mariadb|postgresql|timescale|cockroachdb)$/.test(login.plugin)
			? 'checked'
			: 'on';
	return undefined;
}

const known = (config: Record<string, ConfigValue | undefined>) =>
	Object.fromEntries(Object.entries(config).filter(([, v]) => v !== undefined)) as ConfigObject;

function settingsOf(login: Login): ConfigObject {
	const { plugin, scheme, host, port, user, password, database } = login;
	const asked = encryptionOf(login);
	const off = asked === 'off';
	const on = !off && asked !== undefined;
	// Over the internet a password is only sent encrypted, unless the text says otherwise
	const encrypted = on || (!off && !isPrivate(host));
	const common = { host, port, user, password };

	switch (plugin) {
		case 'mysql':
		case 'mariadb': {
			const tls = { off: 'false', maybe: 'preferred', on: 'skip-verify', checked: 'true' };
			return known({ ...common, database, tls: tls[asked ?? 'maybe'] });
		}
		case 'mssql':
			return known({ ...common, database, encrypt: !off });
		case 'mongodb':
			return login.uri
				? { connection_uri: login.uri }
				: known({
						...common,
						auth_source: login.authSource ?? database,
						tls: on || (!scheme && encrypted)
					});
		case 'redis':
			return known({
				host,
				port,
				username: user === 'default' ? undefined : user,
				password,
				db: /^\d{1,2}$/.test(database ?? '') ? Number(database) : undefined,
				tls: scheme === 'rediss' || on || (!scheme && encrypted)
			});
		case 'clickhouse':
			return known({
				...common,
				protocol: port === 8123 || port === 8443 ? 'http' : 'native',
				database,
				secure:
					scheme === 'clickhouses' ||
					port === 9440 ||
					port === 8443 ||
					on ||
					(encrypted && port !== 9000 && port !== 8123)
			});
		default:
			// PostgreSQL and those that speak its language
			return known({
				...common,
				ssl_mode:
					asked === 'checked' || login.proof
						? /^verify.ca$/i.test(login.tls ?? '')
							? 'verify-ca'
							: 'verify-full'
						: encrypted
							? 'require'
							: 'disable',
				query_database: database,
				database: plugin === 'timescale' ? database : undefined
			});
	}
}

/** The one connection a text states with its password, or null when it is anything else or could be read in two ways. */
export function parse(pasted: string): Pasted | null {
	if (pasted.length > MAX_LENGTH) return null;
	// What a chat calls code, at the end of the text, is read as if it stood there without the marks
	const text = pasted
		.trim()
		.replace(/^([^`]*)```(?:[a-z]*[ \t]*\r?\n)?([^`]+)```$/i, '$1$2')
		.trim();
	// SQL Server's driver for Java has its address first and then the same settings as elsewhere
	const java = /^(?:jdbc:)?sqlserver:\/\/([^;:,/?@\s]+)(?::(\d+))?;([^\r\n]*)$/i.exec(text);
	if (java)
		return readADO(`Data Source=${java[1]}${java[2] ? `,${java[2]}` : ''};${java[3]}`, text, true);
	if (text.includes('://')) return readAddress(text);
	// "Our database:" may stand on a line of its own above the rest
	const lead = /^[\p{L} ,']{1,80}:[ \t]*\r?\n\s*/u.exec(text)?.[0] ?? '';
	const body = text.slice(lead.length);
	const conninfo = /^psql "([^"]*)"$/.exec(body)?.[1];
	const read = conninfo
		? readLibpq(conninfo)
		: (readCommand(body) ??
			readEnv(body) ??
			readLibpq(body) ??
			readGo(body) ??
			readAzureRedis(body) ??
			readADO(body));
	if (!read || !isProse(lead) || lead.includes(String(read.config.password))) return null;
	return { ...read, text: lead + (conninfo ? `psql "${read.text}"` : read.text) };
}
