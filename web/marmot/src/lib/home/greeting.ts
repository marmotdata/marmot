// The name Home greets someone by: the first word of the first of their name,
// display name and username that is not an email. An account whose name is
// its email (as for accounts signed in from Marmot Cloud, whose name is the
// email on purpose so nobody can pass for someone else) is greeted by its
// display name, or without a name. A username such as cloud:<id> is no name,
// and neither is that of the account every Marmot starts with.
export function greetingName(
	profile: { name?: string | null; display_name?: string | null; username?: string | null } | null
): string | null {
	if (!profile) return null;
	for (const candidate of [profile.name, profile.display_name, profile.username]) {
		const word = candidate?.trim().split(/\s+/)[0];
		if (word && !/[@:]|^admin(istrator)?$/i.test(word))
			return word.charAt(0).toUpperCase() + word.slice(1);
	}
	return null;
}
