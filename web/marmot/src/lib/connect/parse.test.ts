import assert from 'node:assert/strict';
import { test } from 'node:test';
import { holdsPassword, MAX_LENGTH, parse, pastedAfter, withoutPasted } from './parse.ts';

/** What a text gives, as its plugin, the host and the password. */
function read(text: string) {
	const pasted = parse(text);
	return pasted && [pasted.plugin, pasted.config.host, pasted.config.password];
}

test('an address with its login inside, in the ways people paste one', () => {
	for (const text of [
		'postgres://me:s3cretpw@db.internal:5432/shop',
		'  "postgresql://me:s3cretpw@db.internal:5432/shop" ',
		'export DATABASE_URL="postgres://me:s3cretpw@db.internal:5432/shop"',
		'DATABASE_URL=postgres://me:s3cretpw@db.internal:5432/shop',
		'engine = create_engine("postgresql://me:s3cretpw@db.internal:5432/shop")',
		'create_engine("postgresql+psycopg2://me:s3cretpw@db.internal:5432/shop")',
		'jdbc:postgresql://db.internal:5432/shop?user=me&password=s3cretpw',
		'can you connect postgres://me:s3cretpw@db.internal:5432/shop, please?',
		'our shop is postgres://me:s3cretpw@db.internal:5432/shop.\n\nThanks\nAnna'
	]) {
		const pasted = parse(text);
		assert.deepEqual(
			pasted?.config,
			{
				host: 'db.internal',
				port: 5432,
				user: 'me',
				password: 's3cretpw',
				ssl_mode: 'require',
				query_database: 'shop'
			},
			text
		);
		assert.equal(pasted?.place, 'db.internal:5432');
		assert.equal(pasted?.text, text.trim().replace('s3cretpw', '…'));
	}
});

test('a command, a .env file and connection strings', () => {
	const pg = ['postgresql', 'db.internal', 's3cretpw'];
	for (const [text, want] of [
		["$ PGPASSWORD='s3cretpw' psql -h db.internal -p 5432 -U me shop", pg],
		['psql "host=db.internal dbname=shop user=me password=s3cretpw sslmode=require"', pg],
		['host=db.internal port=5432 dbname=shop user=me password=s3cretpw', pg],
		['PGHOST=db.internal\nPGUSER=me\nPGPASSWORD=s3cretpw\nPGDATABASE=shop', pg],
		["Our database:\n# shop\nDB_HOST=db.internal\nDB_PORT=5432\nDB_PASSWORD='s3cretpw'", pg],
		['mysql -h db.internal -u me -ps3cretpw shop', ['mysql', ...pg.slice(1)]],
		['mysql --host=db.internal --password=s3cretpw', ['mysql', ...pg.slice(1)]],
		['redis-cli -h db.internal -a s3cretpw --tls', ['redis', ...pg.slice(1)]],
		[
			'clickhouse-client --host db.internal --secure --password s3cretpw',
			['clickhouse', ...pg.slice(1)]
		],
		['sqlcmd -S db.internal,1433 -U me -P s3cretpw', ['mssql', ...pg.slice(1)]],
		[
			'Server=tcp:db.internal,1433;Initial Catalog=shop;User ID=me;Password=s3cretpw;Encrypt=True;',
			['mssql', ...pg.slice(1)]
		]
	] as [string, string[]][]) {
		assert.deepEqual(read(text), want, text);
		assert.equal(parse(text)?.text, text.replace('s3cretpw', '…'));
	}
});

test('code between the marks a chat puts around it', () => {
	const address = 'postgres://me:s3cretpw@db.internal:5432/shop';
	const want = ['postgresql', 'db.internal', 's3cretpw'];
	for (const text of [
		'```\n' + address + '\n```',
		'```' + address + '```',
		'Here is the connection string:\n```bash\n' + address + '\n```',
		'```sh\nPGPASSWORD=s3cretpw psql -h db.internal -U me shop\n```',
		'Our database:\n```env\nPGHOST=db.internal\nPGPASSWORD=s3cretpw\n```'
	]) {
		assert.deepEqual(read(text), want, text);
		assert.ok(!parse(text)?.text.includes('s3cretpw'), text);
	}
	for (const text of [
		'```\n' + address + '\n``` and ```\nmysql://me:s3cretpw@other.internal/shop\n```',
		'```\n' + address,
		'```\npostgres://me:s3cretpw`@db.internal/shop\n```'
	])
		assert.equal(parse(text), null, text);
});

test('a password with signs in it, escaped or not', () => {
	for (const [written, password] of [
		['p%40ss9', 'p@ss9'],
		['a%2Fb%23c', 'a/b#c'],
		['a:b9', 'a:b9'],
		['100%sure', '100%sure'],
		['$ecret', '$ecret'],
		['a+b', 'a+b']
	])
		assert.equal(
			parse(`postgres://me:${written}@db.internal/shop`)?.config.password,
			password,
			written
		);
});

test('MongoDB keeps an address that alone says where its servers are', () => {
	for (const address of [
		'mongodb+srv://me:s3cret%40@c0.ab1.mongodb.net/?retryWrites=true&w=majority&appName=C0',
		'mongodb://me:s3cretpw@a.internal:27017,b.internal:27017/shop?replicaSet=rs0&tls=true'
	])
		assert.deepEqual(parse(`here: ${address}`)?.config, { connection_uri: address });
});

test('SQL Server, and services that answer to the address of PostgreSQL', () => {
	const config = {
		host: 'sql.acme.io',
		port: 1433,
		user: 'me',
		password: 's3cretpw',
		database: 'shop',
		encrypt: true
	};
	for (const text of [
		'sqlserver://me:s3cretpw@sql.acme.io:1433?database=shop&encrypt=true',
		'mssql+pyodbc://me:s3cretpw@sql.acme.io:1433/shop?driver=ODBC+Driver+18+for+SQL+Server',
		'jdbc:sqlserver://sql.acme.io:1433;databaseName=shop;user=me;password=s3cretpw;encrypt=true;'
	])
		assert.deepEqual(parse(text)?.config, config, text);
	const pg = (host: string) => parse(`postgres://me:s3cretpw@${host}/shop`)?.plugin;
	assert.equal(pg('x.y.tsdb.cloud.timescale.com:33000'), 'timescale');
	assert.equal(pg('x.cockroachlabs.cloud:26257'), 'cockroachdb');
	assert.equal(pg('dw.abc.eu-west-1.redshift.amazonaws.com:5439'), undefined);
});

test('encryption is off only when the text says so itself or the host is this machine', () => {
	const off = (text: string) => {
		const config = parse(text)?.config;
		assert.ok(config, text);
		return [config.ssl_mode, config.tls, config.secure, config.encrypt].some(
			(v) => v === 'disable' || v === false || v === 'false'
		);
	};
	for (const text of [
		'postgres://me:s3cretpw@localhost/shop',
		'postgres://me:s3cretpw@127.0.0.1:5432/shop',
		'postgres://me:s3cretpw@db.acme.io/shop?sslmode=disable',
		'mongodb://me:s3cretpw@localhost/shop',
		'mongodb://me:s3cretpw@db.internal/shop?tls=false',
		'redis://:s3cretpw@cache.internal:6379/0',
		'clickhouse://me:s3cretpw@db.internal:9000/shop?secure=false',
		'mysql://me:s3cretpw@db.internal/shop?ssl-mode=DISABLED'
	])
		assert.ok(off(text), text);
	for (const text of [
		'postgres://me:s3cretpw@10.0.0.4/shop',
		'PGPASSWORD=s3cretpw psql -h db -U me shop',
		'mongodb://me:s3cretpw@10.0.0.4/shop',
		'rediss://:s3cretpw@cache.internal:6379/0',
		'redis://:s3cretpw@cache.internal:6379/0?ssl=true',
		'redis-cli -h cache.internal -a s3cretpw',
		'clickhouse://me:s3cretpw@db.internal:9000/shop',
		'clickhouse://me:s3cretpw@db.internal:8123/shop',
		'mysql://me:s3cretpw@db.internal/shop',
		'postgres://me:s3cretpw@db.internal/shop with no TLS'
	])
		assert.ok(!off(text), text);
	// A flag beside an address or a setting its driver doesn't know may ask for it
	for (const text of [
		'redis-cli --tls -u redis://:s3cretpw@cache.internal:6379/0',
		'redis-cli -u "redis://:s3cretpw@cache.internal:6379/0" --tls',
		'mongosh "mongodb://me:s3cretpw@localhost/shop" --ssl',
		'clickhouse-client --secure "clickhouse://me:s3cretpw@localhost:9000/shop"',
		'me:s3cretpw@tcp(db.internal:3306)/shop?ssl-mode=REQUIRED',
		'me:s3cretpw@tcp(db.internal:3306)/shop?tls=false&TLS=true'
	])
		assert.equal(parse(text), null, text);
	assert.ok(parse('redis-cli -u redis://:s3cretpw@cache.internal:6379/0'));
	// The plugin takes this address as it is, so nothing would turn encryption on
	assert.equal(parse('mongodb://me:s3cretpw@a.internal:27017,b.internal:27017/shop'), null);
});

// Each of these could put a password beside a host it does not belong to, or in a field that shows it, or is an example
test('takes nothing where a text is not wholly understood', () => {
	for (const text of [
		'jdbc:sqlserver://a.io;user=me;password=s3cretpw;serverName=b.io',
		'jdbc:sqlserver://a.io;user=me;password=s3cretpw;server=b.io',
		'jdbc:sqlserver://a.io;user=me;password=s3;cretpw',
		'MONGODB_URI=mongodb+srv://<username>:<password>@cluster0.abcde.mongodb.net/<dbname>',
		'DB_HOST=db\nDB_PASSWORD=Local12345\nDB_URL=postgres://reader@reporting-db.prod.io/shop',
		'POSTGRES_HOST=postgres\nPOSTGRES_PASSWORD=Local1234\nPOSTGRES_URL=postgresql://reader@analytics.corp.io/dw',
		'postgres://app:Sekret991@db\nstaging.corp.io',
		'redis://:Sekret991@cache.corp.io\nthanks',
		'postgres://a:Sekret991@pg.corp.io:5432\n1',
		'redis://default:Pa@ss/w0rd@cache.corp.io',
		'redis://default:Pa/ss@cache.corp.io',
		'redis://default:12/ss@cache.corp.io',
		'redis://default:Pa#ss@cache.corp.io',
		'postgres://default:Pa?ss@cache.corp.io',
		'sqlserver://sa:Pa@ss#1@sql.corp.io:1433/Sales',
		'[redis]\nhost = a.corp.io\nuser = u\nkafka://b.corp.io:9092\npassword: Sekret991',
		'app:Sekret991@tcp(db1:3306)/shop rep:Sekret992@tcp(db2:3306)/x',
		'postgres://app:Sekret991@old.acme.io:5432/shop?host=pg.acme.io',
		'postgres://app:Sekret991@old.acme.io:5432/shop?hostaddr=1.2.3.4',
		'mysql -h db.acme.io -u root -password Sekret991',
		'mysql -h db.acme.io -u root -pass Sekret991',
		'mysql -h db.acme.io -u root -p Sekret991',
		'mysql -h db.acme.io -u root --password Sekret991',
		'psql -h db.acme.io -U app -w Sekret991 shop',
		'psql -h db.acme.io -U app -d "ANALYST password Sekret991"',
		'SENTRY_DSN=https://abc123def456@o1234.ingest.sentry.io/5678\nLOG_LEVEL=info',
		'API_URL=https://svc:pwpw12@api.x.io',
		'postgres://postgres:YOUR_PASSWORD@db.abcd.supabase.co/x',
		'postgres://dbuser:dbpass@db.example.com/x',
		'postgres://a:Sekret991@h1.io/x postgres://b@h2.io/x password Sekret991',
		'redis://u@a.io and postgres://b:Sekret991@h.io/x',
		'Server=db1;Encrypt=true;Password=a;b;Server=db2',
		'Server=db1;Encrypt=true;User ID=u;Password=Sekret991;Data Source=db2',
		'DB_HOST=a\nDB_HOST=b\nDB_PORT=5432\nDB_PASSWORD=Sekret991',
		'DB_HOST=a\nREDIS_PASSWORD=Sekret991\nDB_PORT=5432',
		'mysql://u:Sekret991@a:3306,b:3306/x',
		'postgres://u:Sekret991@ db.corp.io/x',
		'postgres://u:Sekret991@db .corp.io/x',
		'postgres://u:Sekret991@db:99999/x',
		'psql "host=a dbname=b password=Sekret991 host=c"',
		'redis-cli -h a -a Sekret991 -h b',
		'redis-cli -h a -a Sekret991; psql -h b',
		'postgres://me@db.internal/shop',
		'what does postgres:// mean?',
		'my password is hunter2',
		''
	])
		assert.equal(parse(text), null, text);
});

// Its place in an address tells a password, so none of these words is left for the model
test('any word is a password in its place in an address', () => {
	for (const [text, password, want] of [
		[
			'connect postgres://postgres:postgres@localhost:5432/shop',
			'postgres',
			'connect postgres://postgres:…@localhost:5432/shop'
		],
		[
			'Connect my postgres: postgres://postgres:postgres@localhost/postgres',
			'postgres',
			'Connect my postgres: postgres://postgres:…@localhost/postgres'
		],
		[
			'jdbc:postgresql://localhost/shop?user=postgres&password=postgres',
			'postgres',
			'jdbc:postgresql://localhost/shop?user=postgres&password=…'
		],
		['mysql://root:root@localhost/shop', 'root', 'mysql://root:…@localhost/shop'],
		['root:root@tcp(localhost:3306)/shop', 'root', 'root:…@tcp(localhost:3306)/shop'],
		['mongodb://admin:admin@localhost:27017', 'admin', 'mongodb://admin:…@localhost:27017'],
		[
			'postgres://postgres:password@localhost/shop',
			'password',
			'postgres://postgres:…@localhost/shop'
		],
		['redis://:password@localhost', 'password', 'redis://:…@localhost'],
		['postgres://a:mysecretpassword@h.io/db', 'mysecretpassword', 'postgres://a:…@h.io/db'],
		['postgres://a:my-secret-pw@h.io/db', 'my-secret-pw', 'postgres://a:…@h.io/db'],
		['postgres://a:password123@h.io/db', 'password123', 'postgres://a:…@h.io/db'],
		[
			'our example shop postgres://a:example@h.io/db',
			'example',
			'our example shop postgres://a:…@h.io/db'
		]
	]) {
		const pasted = parse(text);
		assert.equal(pasted?.config.password, password, text);
		assert.equal(pasted?.text, want);
		assert.deepEqual(pasted?.secrets, [], 'an ordinary word stays in what is said later');
	}
	assert.equal(
		parse('mongodb+srv://user:pass@c.mongodb.net/x')?.text,
		'mongodb+srv://user:…@c.mongodb.net/x'
	);
});

test('a password that stands beside its address too is taken out there as well', () => {
	for (const [text, want] of [
		[
			'kestrel is for postgres://me:kestrel@db.internal/shop',
			'… is for postgres://me:…@db.internal/shop'
		],
		[
			'a small db is at postgres://me:db@pg.internal/shop',
			'a small … is at postgres://me:…@pg.internal/shop'
		],
		[
			'a small adb is at postgres://me:db@pg.internal/shop',
			'a small adb is at postgres://me:…@pg.internal/shop'
		],
		[
			'blue moon is postgres://me:blue%20moon@pg.internal/shop',
			'… is postgres://me:…@pg.internal/shop'
		]
	])
		assert.equal(parse(text)?.text, want);
	assert.deepEqual(parse('postgres://me:kestrel@db.internal/shop')?.secrets, ['kestrel']);
});

test('the place tells in the other forms too', () => {
	for (const password of ['sa', 'password']) {
		const settings = (shown: string) =>
			`jdbc:sqlserver://localhost:1433;databaseName=shop;user=sa;password=${shown};encrypt=true`;
		const pasted = parse(settings(password));
		assert.equal(pasted?.config.password, password);
		assert.equal(pasted?.text, settings('…'));
	}
	assert.equal(
		parse('Our shop database:\nshop:shop@tcp(localhost:3306)/shop')?.text,
		'Our shop database:\nshop:…@tcp(localhost:3306)/shop'
	);
});

test('ordinary words stay whole', () => {
	assert.equal(
		parse('reorders sit in postgres://me:orders@h.io/shop')?.text,
		'reorders sit in postgres://me:…@h.io/shop'
	);
	assert.deepEqual(parse('mysql://app:postgres@localhost/shop')?.secrets, []);
});

test('later messages lose every password pasted before them and no ordinary word', () => {
	const before = [
		'postgres://me:Blu3moon@db.internal/shop',
		'postgres://postgres:postgres@localhost/shop',
		'jdbc:mysql://localhost/shop?user=root&password=root'
	].map((text) => parse(text)!);
	for (const [message, want] of [
		['the login Blu3moon failed on the first one', 'the login … failed on the first one'],
		[
			'why does postgres://postgres:postgres@localhost/shop not work on port 5433?',
			'why does postgres://postgres:…@localhost/shop not work on port 5433?'
		],
		['how big is my postgres database, root?', 'how big is my postgres database, root?'],
		['password=root is refused', 'password=… is refused']
	])
		assert.equal(withoutPasted(message, before), want);
});

test('a password of letters is known again where it touches other text', () => {
	for (const password of ['kestrel', 'KxqZvbTrnm']) {
		const before = [parse(`postgres://me:${password}@db.internal/shop`)!];
		for (const text of [
			`mysql -h h -u me -p${password} fails`,
			`mongosh -p${password}`,
			`["mysql","-p${password}"]`,
			`密码是${password}吗`
		])
			assert.ok(!withoutPasted(text, before).includes(password), text);
	}
	const short = [parse('jdbc:postgresql://localhost/shop?user=sa&password=sa')!];
	assert.equal(withoutPasted('password=sausage', short), 'password=sausage');
	const dollars = [parse('postgres://a$$b:a$$b@h.io/shop')!];
	assert.equal(withoutPasted('postgres://a$$b:a$$b@h.io/x', dollars), 'postgres://a$$b:…@h.io/x');
});

test('a password that has an earlier one in it leaves no tail', () => {
	const first = parse('postgres://me:Kestrel_77x@h1.io/shop')!;
	const second = parse('mysql://me:Kestrel_77x-Two@h2.io/shop')!;
	for (const before of [
		[first, second],
		[second, first]
	])
		assert.equal(withoutPasted('it is Kestrel_77x-Two, not Kestrel_77x', before), 'it is …, not …');
	const setting = parse('postgres://h1.io/shop?user=me&password=Kestrel_77x')!;
	assert.equal(withoutPasted('password=Kestrel_77x-Two', [setting, second]), 'password=…');
});

test('a new paste keeps its host and loses the passwords pasted before', () => {
	const docker = parse('mysql://app:docker@h1.io/shop')!;
	const strong = parse('mysql://app:KxqZvbTrnm@h1.io/shop')!;
	const next = parse('postgres://me:Blu3moon@docker/shop')!;
	assert.equal(pastedAfter(next, [docker, strong]).text, 'postgres://me:…@docker/shop');
	const cache = parse('redis://default:shop_1234567@cache/0')!;
	const other = parse('postgres://me:Blu3moon@h.io/shop_1234567')!;
	assert.equal(pastedAfter(other, [cache]).text, 'postgres://me:…@h.io/shop_1234567');
	const told = parse('KxqZvbTrnm was the old one, now postgres://me:Blu3moon@docker/shop')!;
	assert.ok(!pastedAfter(told, [strong]).text.includes('KxqZvbTrnm'));
});

test('a heading may hold the word that is the password', () => {
	for (const [text, want] of [
		['Our home database:\napp:home@tcp(localhost:3306)/shop', 'app:…@tcp(localhost:3306)/shop'],
		['Some shop database:\napp:me@tcp(localhost:3306)/shop', 'app:…@tcp(localhost:3306)/shop']
	])
		assert.equal(parse(text)?.text.split('\n')[1], want);
});

test('a form knows which settings hold the password, also when it is an ordinary word', () => {
	const pasted = parse('mongodb+srv://shop:shop@c.mongodb.net/x')!;
	assert.ok(holdsPassword(pasted, 'connection_uri'));
	const plain = parse('postgres://postgres:postgres@localhost/shop')!;
	assert.deepEqual(
		Object.keys(plain.config).filter((name) => holdsPassword(plain, name)),
		['password']
	);
});

test('never less encryption than the text asks for', () => {
	const tls = (text: string) => {
		const config = parse(text)?.config;
		return config && (config.ssl_mode ?? config.tls ?? config.encrypt);
	};
	for (const [text, want] of [
		['me:Blu3moon@tcp(h.io:3306)/db?tls=true', 'true'],
		['me:Blu3moon@tcp(h.io:3306)/db?tls=skip-verify', 'skip-verify'],
		['me:Blu3moon@tcp(h.io:3306)/db', 'preferred'],
		['me:Blu3moon@tcp(h.io:3306)/db?tls=custom', undefined],
		['mysql://me:Blu3moon@db.internal/x?sslaccept=strict', 'true'],
		['mysql://me:Blu3moon@db.internal/x?ssl-mode=REQUIRED', 'skip-verify'],
		['mysql://me:Blu3moon@db.internal/x?ssl=%7B%22rejectUnauthorized%22%3Atrue%7D', undefined],
		['postgres://me:Blu3moon@db.internal/x?sslmode=prefer', 'require'],
		['(see postgres://me:Blu3moon@db.internal/x?sslmode=require).', 'require'],
		['postgres://me:Blu3moon@db.internal/x?sslmode=require。', 'require'],
		['postgres://me:Blu3moon@db.internal/x?sslmode=verify_ca', 'verify-ca'],
		['postgres://me:Blu3moon@db.internal/x?sslmode=bogus', undefined],
		['jdbc:postgresql://db.internal/x?user=me&password=Blu3moon&ssl=true', 'verify-full'],
		['postgres://me:Blu3moon@h.io/x?sslmode=require&channel_binding=require', 'verify-full'],
		['host=h.io dbname=x user=me password=Blu3moon channel_binding=require', 'verify-full'],
		['postgres://me:Blu3moon@h.io/x?sslmode=disable&channel_binding=require', undefined],
		['postgres://me:Blu3moon@db.internal/x?sslrootcert=system', 'verify-full'],
		['postgres://me:Blu3moon@h.io/x?sslmode=require&sslrootcert=/ca.crt', undefined],
		['sqlserver://me:Blu3moon@h.io:1433?encrypt=disable', false],
		['sqlserver://me:Blu3moon@h.io:1433?encrypt=false', undefined],
		['Server=h.io;Initial Catalog=x;User ID=me;Password=Blu3moon;Encrypt=Optional', undefined],
		[
			'Host=h.io;Username=me;Password=Blu3moon;SSL Mode=Require;Trust Server Certificate=false',
			undefined
		],
		['me:Blu3moon@tcp(h.io:3306)/db?serverPubKey=ours', undefined],
		['postgres://me:Blu3moon@db.internal/x?sslmode=require&ssl=false', undefined]
	] as const)
		assert.equal(tls(text), want, text);
});

test('no second secret stays in the text, in whatever language it is named', () => {
	for (const rest of [
		'clave: mandarina',
		'contraseña mandarina',
		'senha: mandarina',
		'пароль мандарин',
		'hasło mandarynka',
		'Kennwort: Mandarine',
		'密码：芝麻开门',
		'login root:Velvet-Thunder',
		'root / Velvet',
		'ops (Velvet)',
		'root → Velvet',
		'codeword Velvet',
		'login with Velvet',
		'the old one was Velvet!Thunder'
	])
		for (const text of [
			`postgres://a:Blu3moon@h.io/db ${rest}`,
			`${rest} postgres://a:Blu3moon@h.io/db`
		])
			assert.equal(parse(text), null, text);
	assert.equal(parse('Velvet99Thunder: postgresql://a:Blu3moon@h.io/db'), null);
	assert.equal(parse('Velvet=postgresql://a:Blu3moon@h.io/db'), null);
});

test('the words around a connection are no part of it', () => {
	for (const text of [
		'postgres://a:Blu3moon@h.io/sales请帮我连接',
		'mysql -h h.io -u a -pBlu3moon, thanks',
		'mysql -h h.io -u a -phone shop',
		'redis-cli -h h.io -a Blu3moon.',
		'redis-cli -h h.io -a Blu3moon。',
		'PGHOST=h.io\nPGPASSWORD=Blu3moon;',
		'host=h.io dbname=d user=me password=Blu3moon!',
		'host=h.io password=Blu3moon; dbname=d user=me',
		'host=h.io dbname=d user=me password=Blu3moon`',
		'redis-cli -h h.io -a Blu3moon-',
		'jdbc:mysql://h.io/d?user=me&password=Blu3moon~',
		'Host=h.io;Username=me;Database=d;Password=Blu3moon…',
		'postgres://a:Blu3moon@h.io/sales.Thanks',
		'postgres://a:Blu3moon@h.io/sales-Danke',
		'postgres://a:Blu3moon@h.io/sales-',
		'Host=h.io;Username=me;Database=d;Password=Blu3moon.',
		'postgres://a:Blu3moon@dw.x.cn-north-1.redshift.amazonaws.com.cn/db'
	])
		assert.equal(parse(text), null, text);
	assert.equal(parse('it is postgres://a:Blu3moon@h.io/sales...')?.config.query_database, 'sales');
});

test('no text takes long to read', () => {
	const begin = performance.now();
	for (const [before, again, after] of [
		['host: a\n', ' ', 'user: b'],
		['A: ', ' ', 'x'],
		['psql ', "'a", ''],
		['psql "', 'a', ''],
		['postgres://', 'a', ''],
		['postgres://a:b@', 'a.', '!'],
		['postgres://a:b@', 'a-', '!'],
		['postgres://a:Sekret9@h', ' ', 'x'],
		['postgres://a:Sekret9@h', '\n', 'x'],
		['', '://', ''],
		['```', ' ', '```'],
		['', '`', 'a'],
		['', 'jdbc:', '://'],
		['', 'a', '://'],
		['', 'a=b ', ''],
		['', 'DB_A=b\n', ''],
		['', 'Encrypt=b;', '']
	]) {
		const room = MAX_LENGTH - before.length - after.length;
		parse(before + again.repeat(Math.floor(room / again.length)) + after);
	}
	// Together they take a few milliseconds, so this only fails when one of them grows out of hand
	assert.ok(performance.now() - begin < 1_000);
	assert.equal(parse(`postgres://me:s3cretpw@db.internal/${'a'.repeat(MAX_LENGTH)}`), null);
});

test('nothing when a host, a password or another secret could be read wrongly', () => {
	for (const text of [
		'Server=h.io;Database=x;User Id=me;Password=Blu3moon;',
		'Host=h.io;Port=8443;Username=me;Password=Blu3moon;Database=d',
		'"postgres://a:Blu3moon@pg" + region + ".h.io/db"',
		'"postgres://a:Blu3moon@pg1" ".h.io/db"',
		'url = "jdbc:mysql://h.io/db?user=a&password=Blu" + "3moon"',
		'url = "jdbc:postgresql://h.io/db?user=a&password=Blu"3moon"',
		'url = "jdbc:postgresql://h.io/db?user=a&password=Blu\\"3moon"',
		'{"url":"jdbc:postgresql://h.io/db?password=Blu3moon\\u0026user=a"}',
		'here: jdbc:mysql://h.io/db?user=a&password=Blu3moon!',
		'PGHOST=h.io\n# PGPASSWORD=Falcon42z\nPGPASSWORD=Blu3moon',
		'postgres://a:Blu3moon@h.io/db OPENAI_API_KEY: Falcon42z',
		'postgres://a:Blu3moon@h.io/db Kennwort Falcon42z',
		'mysql -h h.io -u a -port=3307 shop',
		'mysql -h h.io -u a -pword Blu3moon',
		'postgres://a:Blu%40moon%@h.io/db',
		'postgres://a:Blu3moon\u200b@h.io/db',
		'postgres://a:your_database_password@h.io/db',
		'postgres://a:DATABASE_PASSWORD@h.io/db',
		'postgres://a:Blu3moon@yourserver.database.windows.net/db',
		'here sqlserver://db.corp.io;user=sa;password=P@ssw9rd;database=x',
		'postgres://a:Blu3moon@pg-main corp.io/db',
		'postgres://a:Blu3moon@pg-main\n\ncorp.io',
		'postgres://a:Blu3moon@h.io:54 32/db',
		'postgres://a:Blu3moon@h\u2028.io/db',
		'jdbc:mysql://h.io/db?user=x&password=Blue Moon 77',
		'mysql -h h.io -u x -pw Secret99',
		'JWT_SECRET=abcdefgh\nDATABASE_URL=postgres://a:Blu3moon@h.io/db',
		'DATABASE_URL=postgres://a:Blu3moon@h.io/db\nJWT=abcdefgh',
		'postgres://a:Blu3moon@h.io/db?schema=a;b',
		'Data Source=ORCL;User Id=me;Password=Blu3moon',
		'sqlserver://sa:Blu3moon@h.io/SQLEXPRESS?database=x',
		'Server=h.io;Initial Catalog=x;User Id=me;Password=Blu3moon please connect',
		'postgres://a:Blu3moon@h.io/db password for admin is hunter2',
		...['REDACTED', 'null', '$db_password', '%s'].map((p) => `postgres://a:${p}@h.io/db`),
		'postgres://a:Blu3moon@HOST/db',
		'postgres://a:Blu3moon@your-host/db',
		'postgres://a:Blu3@moon@h.io/db'
	])
		assert.equal(parse(text), null, text);
});

test("the sources' own examples", () => {
	for (const [text, plugin, place] of [
		['postgres://a:Blu3moon@h.io:26257/db', 'cockroachdb', 'h.io:26257'],
		[
			'Driver={ODBC Driver 18 for SQL Server};Server=tcp:x.database.windows.net,1433;Database=d;Uid=me;Pwd=Blu3moon;Encrypt=yes;',
			'mssql',
			'x.database.windows.net:1433'
		],
		[
			'sqlserver://h.io:1433;database=d;user=me;password=Blu3moon;encrypt=true',
			'mssql',
			'h.io:1433'
		],
		['mariadb+mariadbconnector://me:Blu3moon@h.io:3306/d', 'mariadb', 'h.io:3306'],
		['REDISCLI_AUTH=Blu3moon redis-cli -h h.io', 'redis', 'h.io'],
		[
			'jdbc:sqlserver://x.database.windows.net:1433;database=d;user=me@x;password=Blu3moon;encrypt=true;hostNameInCertificate=*.database.windows.net;loginTimeout=30;',
			'mssql',
			'x.database.windows.net:1433'
		],
		['Host=h.io;Username=me;Password=Blu3moon;Database=d', 'postgresql', 'h.io'],
		['Server=h.io;Port=3306;Database=d;Uid=me;Pwd=Blu3moon;', 'mysql', 'h.io:3306'],
		['me:Blu3moon@tcp(h.io:3306)/db?parseTime=true', 'mysql', 'h.io:3306'],
		['mongosh "mongodb+srv://me:Blu3moon@c0.ab1.mongodb.net/db"', 'mongodb', 'c0.ab1.mongodb.net'],
		[
			'x.redis.cache.windows.net:6380,password=Blu3moon,ssl=True,abortConnect=False',
			'redis',
			'x.redis.cache.windows.net:6380'
		],
		['clickhouse client --host h.io --secure --password Blu3moon', 'clickhouse', 'h.io'],
		['jdbc:ch://me:Blu3moon@h.io:8443/db', 'clickhouse', 'h.io:8443'],
		['clickhouse://me:Blu3moon@h.io:9440/db?secure', 'clickhouse', 'h.io:9440']
	]) {
		const pasted = parse(text);
		assert.deepEqual(
			[pasted?.plugin, pasted?.place, pasted?.config.password ?? 'Blu3moon'],
			[plugin, place, 'Blu3moon'],
			text
		);
		assert.equal(pasted?.text, text.replace('Blu3moon', '…'));
	}
});
