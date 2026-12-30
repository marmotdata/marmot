// A regular list such as "0,5,10,…,55" or "0/5" says the same as "*/5", which is the only way the describers read as "Every 5 minutes".
function regular(field: string, size: number): string {
	if (field.startsWith('*/')) return field;
	let step = 0;
	const from = /^0(?:-(\d+))?\/(\d+)$/.exec(field);
	if (from) {
		step = Number(from[2]);
		if (from[1] !== undefined && Number(from[1]) + step < size) return field;
	} else {
		const values = field.split(',').map(Number);
		if (values.length < 2 || values[0] !== 0) return field;
		step = values[1];
		if (values.length !== size / step || values.some((v, i) => v !== i * step)) return field;
	}
	return step > 0 && step < size && size % step === 0 ? `*/${step}` : field;
}

/** The same schedule with evenly spaced minutes and hours written as steps, whichever way they were given. */
export function regularCron(cron: string): string {
	const fields = cron.trim().split(/\s+/);
	if (fields.length !== 5) return cron;
	const [minute, hour, ...days] = fields;
	return [regular(minute, 60), regular(hour, 24), ...days].join(' ');
}
