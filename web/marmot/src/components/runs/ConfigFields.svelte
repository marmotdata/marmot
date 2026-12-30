<script lang="ts">
	import { untrack } from 'svelte';
	import '@marmotdata/elements/fieldset.js';
	import '@marmotdata/elements/number-field.js';
	import { m } from '#lib/paraglide/messages.js';
	import { formatList } from '#lib/utils/format.ts';
	import ListInput from './ListInput.svelte';
	import GitHubConnect from './GitHubConnect.svelte';
	import CommunitySignIn from './CommunitySignIn.svelte';
	import SignInMethods from './SignInMethods.svelte';
	import { SignInChoice } from './signInChoice.svelte.ts';
	import type { SignInMethod } from '#lib/integrations/signIn.ts';
	import {
		communitySignIns,
		isCommunityId,
		listCommunity,
		type CommunitySignIn as SignIn,
		type Permissions
	} from '#lib/plugins/community.ts';
	import { offersGitHubConnect } from '#lib/plugins/permissions.ts';
	import { getGitHubStatus, type GitHubStatus } from '#lib/integrations/github.ts';
	import {
		AWS_PLUGINS,
		FOLDED_GROUPS,
		groupFields,
		CLOUD_SIGN_IN,
		shouldHideField,
		type ConfigField,
		type ConfigObject,
		type ConfigValue
	} from './pipeline';
	import { sentFrom } from './link';

	interface AwsStatus {
		available: boolean;
		sources: string[];
		error?: string;
	}

	interface Props {
		pluginId: string;
		spec: ConfigField[];
		config: ConfigObject;
		fieldErrors: Record<string, string>;
		awsStatus?: AwsStatus | null;
		// A link chose the address, so every one it could have filled in is said beside each secret
		fromLink?: boolean;
		// Called after any edit, with the path of the field that changed
		onedit: (path: string) => void;
		// Unfolds the settings of the plugin's tools, whose lists say what may be read
		toolsOpen?: boolean;
		// Whether a saved pipeline shows a top-level setting's default that nobody has chosen
		unchosen?: (path: string) => boolean;
		// The ways the plugin declares to sign in, and the identities this server can sign in with
		signIn?: SignInMethod[];
		identities?: string[];
		// The way chosen, kept by the form so that it outlives a visit to another step
		signInId?: string;
		// The setting still to be filled in for the way chosen, or empty
		signInMissing?: string;
		// Whether the steps to have the source trust Marmot are unfolded
		stepsOpen?: boolean;
		pluginName?: string;
		pipelineName?: string;
		// Of a pipeline that exists already: its id, and its settings as they were saved
		pipelineId?: string;
		saved?: ConfigObject;
	}

	let {
		pluginId,
		spec,
		config = $bindable(),
		fieldErrors,
		awsStatus,
		fromLink = false,
		onedit,
		toolsOpen = false,
		unchosen,
		signIn = [],
		identities = [],
		signInId = $bindable(''),
		signInMissing = $bindable(''),
		stepsOpen = $bindable(false),
		pluginName = '',
		pipelineName = '',
		pipelineId,
		saved
	}: Props = $props();

	const choice = new SignInChoice(() => ({
		declared: signIn,
		held: identities,
		spec,
		config,
		saved,
		chosen: signInId,
		choose: (id) => (signInId = id),
		onedit
	}));
	$effect.pre(() => {
		signInMissing = choice.missing;
	});

	// What an approved community plugin may do, for the github sign-in it may declare; unknown until the list arrives, and then only a pasted token is offered
	let approved = $state<Permissions | undefined>(undefined);
	$effect(() => {
		const id = pluginId;
		approved = undefined;
		if (!isCommunityId(id)) return;
		listCommunity()
			.then((res) => {
				if (id === pluginId) approved = res.plugins.find((p) => p.id === id)?.permissions;
			})
			.catch(() => {
				// Without them the plugin's own token field shows, which a pasted token fills
			});
	});

	// Connect to GitHub stands in for the token field of the core github plugin and of a community plugin that declares the github sign-in, when the spec has the hidden, secret connection field it fills
	let githubConnect = $derived(offersGitHubConnect(pluginId, spec, approved));
	// Connecting names the organisation only for a plugin that has an owner setting
	let hasOwner = $derived(spec.some((f) => f.name === 'owner'));
	// Until the server says it can connect, only the access token is offered
	let githubStatus = $state<GitHubStatus>({ available: false, kind: '', can_set_up: false });
	$effect(() => {
		if (!githubConnect) return;
		let asked = false;
		const ask = () => {
			if (document.hidden || (asked && githubStatus.available)) return;
			asked = true;
			getGitHubStatus().then((s) => (githubStatus = s));
		};
		untrack(ask);
		// Whoever sets up the App in another tab comes back to this one
		window.addEventListener('focus', ask);
		document.addEventListener('visibilitychange', ask);
		return () => {
			window.removeEventListener('focus', ask);
			document.removeEventListener('visibilitychange', ask);
		};
	});

	// A community plugin's one-click OAuth sign-ins, by the setting each fills
	let signIns = $state<Record<string, SignIn>>({});
	$effect(() => {
		const id = pluginId;
		signIns = {};
		if (!isCommunityId(id)) return;
		communitySignIns(id)
			.then((res) => {
				if (id === pluginId)
					signIns = Object.fromEntries(res.sign_ins.map((s) => [s.token_field, s]));
			})
			.catch(() => {
				// Without them the plugin's own token field shows, which a pasted token fills
			});
	});

	// A plugin's settings in the sections its spec names: the connection essentials first, then Authentication and Discovery, then the rarely touched groups folded
	let layout = $derived.by(() => {
		const { essentials, groups } = groupFields(spec);
		const stays = (f: ConfigField) => !choice.places(f.name);
		return {
			essentials: essentials.filter(stays),
			// What the choice of a way to sign in decides stands under it
			signIn: spec.filter((f) => !f.hidden && !stays(f)),
			groups: groups
				.map((g) => ({ ...g, fields: g.fields.filter(stays) }))
				.filter((g) => g.fields.length > 0)
		};
	});

	function isHidden(field: ConfigField, obj: ConfigObject, path: string): boolean {
		if (choice.current) {
			if (choice.hides(path) || (field.hidden && !isSet(obj[field.name]))) return true;
			// The server's own credentials rule out others only for whoever chose them
			if (obj.use_default === true && choice.hides('credentials.use_default'))
				return shouldHideField(field, { ...obj, use_default: false }, config);
		}
		return shouldHideField(field, obj, config);
	}
	const isRequired = (field: ConfigField, path: string) => field.required || choice.requires(path);

	function hasError(name: string): boolean {
		return Object.keys(fieldErrors).some(
			(path) => path === name || path.startsWith(`${name}.`) || path.startsWith(`${name}[`)
		);
	}

	// The GitHub plugin reads private repositories for other sources only once someone has chosen that
	function describe(field: ConfigField, path: string): string {
		return pluginId === 'github' && path === 'find_sources' && unchosen?.(path)
			? `${field.description} ${m.pipelines_find_sources_unchosen()}`
			: field.description;
	}

	const isSet = (value: ConfigValue | undefined): boolean =>
		value && typeof value === 'object' ? Object.values(value).some(isSet) : !!value;

	function set(obj: ConfigObject, name: string, value: ConfigValue, path: string) {
		obj[name] = value;
		onedit(path);
	}

	function inputType(field: ConfigField): 'password' | 'url' | 'text' {
		if (field.type === 'password' || field.sensitive) return 'password';
		if (field.name.toLowerCase() === 'url') return 'url';
		return 'text';
	}

	/** Where a secret goes and how, as the form has it now. */
	function goesTo(path: string): string {
		const { address, encrypted } = sentFrom(path, spec, config, fromLink, shouldHideField);
		if (!address) return '';
		if (encrypted === undefined) return m.pipelines_link_sent_to({ address });
		return (encrypted ? m.pipelines_link_sent_to_encrypted : m.pipelines_link_sent_to_plain)({
			address
		});
	}

	/** What stands under a field for a secret: what it is and then where it goes. */
	function helpFor(field: ConfigField, path: string): string {
		const about = field.description?.trim() ?? '';
		return [about && !/[.!?]$/.test(about) ? `${about}.` : about, goesTo(path)]
			.filter((part) => part)
			.join(' ');
	}
	const isNumber = (field: ConfigField) =>
		field.type === 'int' || field.type === 'number' || field.type === 'integer';
	const isBool = (field: ConfigField) => field.type === 'bool' || field.type === 'boolean';
	// Switches, lists and nested groups take a whole row; short inputs sit side by side
	const isWide = (field: ConfigField) =>
		isBool(field) || field.type === 'multiselect' || field.type === 'object';
</script>

{#snippet fieldGrid(fields: ConfigField[], obj: ConfigObject, prefix: string)}
	<div class="config-grid">
		{#each fields as field (field.name)}
			{@const path = prefix ? `${prefix}.${field.name}` : field.name}
			{#if githubConnect && path === 'token' && !choice.hides('token')}
				<div class="wide">
					<GitHubConnect
						bind:config
						status={githubStatus}
						sentTo={goesTo('token')}
						{onedit}
						{hasOwner}
					>
						{#snippet token()}
							{@render renderField(field, field.name, obj)}
						{/snippet}
					</GitHubConnect>
				</div>
			{:else if signIns[path] && !isHidden(field, obj, path)}
				<div class="wide">
					<CommunitySignIn
						{pluginId}
						signIn={signIns[path]}
						value={obj[field.name]}
						sentTo={goesTo(path)}
						onchange={(value) => {
							if (value === undefined) delete obj[field.name];
							else obj[field.name] = value;
							onedit(path);
						}}
					>
						{#snippet token()}
							{@render renderField(field, path, obj)}
						{/snippet}
					</CommunitySignIn>
				</div>
			{:else if !isHidden(field, obj, path)}
				<div class={isWide(field) ? 'wide' : undefined}>
					{@render renderField(field, path, obj)}
				</div>
			{/if}
		{/each}
	</div>
{/snippet}

{#snippet renderField(field: ConfigField, path: string, obj: ConfigObject)}
	{#if field.type === 'object' && field.is_array && field.fields}
		{@const items = (obj[field.name] as ConfigObject[] | undefined) ?? []}
		<mm-fieldset
			label={field.label}
			description={field.description}
			error={fieldErrors[path]}
			data-field-path={path}
		>
			<div class="mm-stack" style="--mm-gap: var(--space-4)">
				{#each items as item, index (index)}
					<div class="mm-stack" style="--mm-gap: var(--space-3)">
						{@render fieldGrid(field.fields, item, `${path}[${index}]`)}
						<div>
							<mm-button
								size="sm"
								variant="ghost"
								icon="delete"
								onclick={() =>
									set(
										obj,
										field.name,
										items.filter((_, i) => i !== index),
										path
									)}
							>
								{m.pipelines_remove_item({ label: field.label })}
							</mm-button>
						</div>
					</div>
				{/each}
				<div>
					<mm-button
						size="sm"
						variant="secondary"
						icon="add"
						onclick={() => {
							const next: ConfigObject = {};
							for (const f of field.fields ?? []) next[f.name] = (f.default as ConfigValue) ?? '';
							set(obj, field.name, [...items, next], path);
						}}
					>
						{m.pipelines_add_field_item({ label: field.label })}
					</mm-button>
				</div>
			</div>
		</mm-fieldset>
	{:else if field.type === 'object' && field.fields}
		{@const nested = (obj[field.name] as ConfigObject | undefined) ?? {}}
		<mm-fieldset label={field.label} description={field.description} data-field-path={path}>
			{@render fieldGrid(field.fields, nested, path)}
		</mm-fieldset>
	{:else if isBool(field)}
		<mm-switch
			label={field.label}
			description={describe(field, path)}
			checked={obj[field.name] === true}
			error={fieldErrors[path]}
			data-field-path={path}
			onmm-change={(e: CustomEvent<{ checked: boolean }>) =>
				set(obj, field.name, e.detail.checked, path)}
		></mm-switch>
	{:else if field.type === 'multiselect'}
		<ListInput
			label={field.label}
			help={field.description}
			placeholder={field.placeholder}
			mono
			required={isRequired(field, path)}
			error={fieldErrors[path]}
			fieldPath={path}
			values={(obj[field.name] as string[] | undefined) ?? []}
			onchange={(values) => set(obj, field.name, values, path)}
		/>
	{:else if field.options && field.options.length > 0}
		<mm-select
			label={field.label}
			help={field.description}
			required={isRequired(field, path)}
			optional={!isRequired(field, path)}
			error={fieldErrors[path]}
			value={String(obj[field.name] ?? '')}
			data-field-path={path}
			style="inline-size: 100%"
			onmm-change={(e: CustomEvent<{ value: string }>) =>
				set(obj, field.name, e.detail.value, path)}
		>
			{#each field.options as option (option.value)}
				<mm-option value={option.value}>{option.label}</mm-option>
			{/each}
		</mm-select>
	{:else if isNumber(field)}
		<mm-number-field
			label={field.label}
			help={field.description}
			required={isRequired(field, path)}
			optional={!isRequired(field, path)}
			min={field.validation?.min}
			max={field.validation?.max}
			placeholder={field.placeholder ??
				(field.default !== undefined && field.default !== null ? String(field.default) : '')}
			error={fieldErrors[path]}
			value={obj[field.name] === undefined || obj[field.name] === null
				? ''
				: String(obj[field.name])}
			data-field-path={path}
			onmm-input={(e: CustomEvent<{ value: string }>) =>
				set(obj, field.name, e.detail.value === '' ? undefined : Number(e.detail.value), path)}
		></mm-number-field>
	{:else}
		{@const type = inputType(field)}
		<mm-text-field
			{type}
			label={field.label}
			help={type === 'password' ? helpFor(field, path) : field.description}
			required={isRequired(field, path)}
			optional={!isRequired(field, path)}
			mono={type !== 'password'}
			autocomplete={type === 'password' ? 'new-password' : 'off'}
			placeholder={field.placeholder ??
				(field.default !== undefined && field.default !== null ? String(field.default) : '')}
			error={fieldErrors[path]}
			value={String(obj[field.name] ?? '')}
			data-field-path={path}
			onmm-input={(e: CustomEvent<{ value: string }>) => set(obj, field.name, e.detail.value, path)}
		></mm-text-field>
	{/if}
{/snippet}

<div class="mm-stack" style="--mm-gap: var(--space-6)">
	{#if AWS_PLUGINS.includes(pluginId) && awsStatus && choice.other}
		{#if awsStatus.available}
			<mm-callout tone="info" heading={m.pipelines_aws_creds_detected_heading()}>
				{m.pipelines_aws_creds_sources({ sources: formatList(awsStatus.sources) })}
				{m.pipelines_aws_creds_detected_hint()}
			</mm-callout>
		{:else if awsStatus.error}
			<mm-callout tone="warning" heading={m.pipelines_aws_creds_not_detected_heading()}>
				{m.pipelines_aws_creds_not_detected_hint()}
			</mm-callout>
		{/if}
	{/if}

	{#if layout.essentials.length > 0}
		<mm-fieldset>
			<mm-heading slot="label" level={3} variant="heading-sm">
				{m.pipelines_group_connection()}
			</mm-heading>
			{@render fieldGrid(layout.essentials, config, '')}
		</mm-fieldset>
	{/if}

	{#if choice.current}
		<SignInMethods
			{choice}
			{pluginId}
			provider={pluginName || pluginId}
			{pipelineName}
			{pipelineId}
			{config}
			bind:stepsOpen
		>
			{@render fieldGrid(layout.signIn, config, '')}
		</SignInMethods>
	{/if}

	{#each layout.groups as group (group.name)}
		{#if FOLDED_GROUPS.has(group.name)}
			<mm-disclosure
				summary={group.name === CLOUD_SIGN_IN ? m.pipelines_group_cloud_sign_in() : group.name}
				open={group.fields.some((f) => hasError(f.name)) ||
					(toolsOpen && group.name === 'Tools') ||
					(group.name === CLOUD_SIGN_IN && group.fields.some((f) => isSet(config[f.name])))}
				heading-level={3}
			>
				{@render fieldGrid(group.fields, config, '')}
			</mm-disclosure>
		{:else}
			<mm-fieldset>
				<mm-heading slot="label" level={3} variant="heading-sm">{group.name}</mm-heading>
				{@render fieldGrid(group.fields, config, '')}
			</mm-fieldset>
		{/if}
	{/each}
</div>

<style>
	.config-grid {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(min(16rem, 100%), 1fr));
		gap: var(--space-4);
		align-items: start;
	}

	.config-grid > .wide {
		grid-column: 1 / -1;
	}
</style>
