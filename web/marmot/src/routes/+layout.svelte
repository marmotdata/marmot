<script lang="ts">
	import '#lib/icon-bundle.ts';
	import '#lib/mm/index.ts';
	import '#lib/plugins/marks.ts';
	import { onMount, untrack, type Snippet } from 'svelte';
	import '../app.css';
	import { page } from '$app/state';
	import { auth, isAnonymousMode } from '#lib/stores/auth.ts';
	import { afterNavigate, goto, onNavigate } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { browser } from '$app/env';
	import { m } from '#lib/paraglide/messages.js';
	import { settingsAttention, refreshSettingsAttention } from '#lib/settings/attention.ts';
	import { myAccess, loadMyAccess, holdsAtRoot, pageOpens } from '#lib/iam/myAccess.ts';
	import { settle } from '#lib/iam/held.ts';
	import { refreshWaitingChanges, waitingChanges } from '#lib/changes/waiting.ts';
	import { settingsGroups } from '#lib/settings/sections.ts';
	import { locale } from '#lib/i18n/index.ts';
	import { userProfile } from '#lib/stores/user.ts';
	import { theme } from '#lib/stores/theme.ts';
	import { notifications, unreadCount } from '#lib/stores/notifications.ts';
	import { encryptionConfigured, allowUnencrypted } from '#lib/stores/encryption.ts';
	import { signInHosts } from '#lib/stores/signInHosts.ts';
	import { fetchApi } from '#lib/api.ts';
	import { recordView, viewedItem } from '#lib/home/api.ts';
	import { toasts } from '#lib/stores/toast.ts';
	import { chrome, mmIcon, type Crumb } from '#lib/mm/index.ts';
	import { beside } from '#lib/mm/room.svelte.ts';
	import Banner from '#lib/components/Banner.svelte';
	import PluginAdvisoryBanner from '#lib/components/PluginAdvisoryBanner.svelte';
	import { advisoryBanner } from '#lib/plugins/advisoryBanner.svelte.ts';
	import AssistantPanel from '#components/assistant/AssistantPanel.svelte';
	import { assistant } from '#lib/assistant/state.svelte.ts';
	import { pageContext } from '#lib/assistant/pageContext.ts';
	import { keepLink, takeLink, withoutLink } from '#lib/assistant/link.ts';
	import ToastContainer from '#components/ui/ToastContainer.svelte';
	import { kindOfType, knowledgeKinds, loadKinds } from '#lib/knowledge/kinds.ts';
	import { addedSearchKind } from '#components/query/catalogSearch.ts';
	import type {
		MmCommandPalette,
		PaletteCommand,
		PaletteResult,
		PaletteSearch
	} from '@marmotdata/elements/command-palette.js';

	let { children }: { children: Snippet } = $props();

	interface BannerConfig {
		enabled: boolean;
		dismissible: boolean;
		variant: 'info' | 'warning' | 'error' | 'success';
		message: string;
		id: string;
	}

	let bannerConfig = $state<BannerConfig | null>(null);
	let checkingAnonymousMode = $state(true);
	let manualNavigation = false;
	let palette = $state<MmCommandPalette>();
	let shell = $state<
		HTMLElement & { mainElement: HTMLElement | null; updateComplete: Promise<boolean> }
	>();

	// SvelteKit resets the window scroll, but under mm-app-shell its shadow <main> is what scrolls.
	afterNavigate(({ type, from, to }) => {
		if (from?.url.pathname !== to?.url.pathname) assistant.pageOpened();
		if (type === 'link' && !to?.url.hash && from?.url.pathname !== to?.url.pathname) {
			shell?.mainElement?.scrollTo({ top: 0 });
		}
	});

	// Pages lay themselves out by the room the panel leaves them, see Room
	$effect(() => {
		const host = shell;
		if (!host || !askable || !assistant.open) return;
		const observer = new ResizeObserver(([entry]) => {
			const main = entry.target as HTMLElement;
			const blade = main.parentNode?.querySelector<HTMLElement>('[part~="blade"]');
			beside.page = entry.contentRect.width;
			beside.withBlade = main.clientWidth + (blade?.offsetWidth ?? 0);
		});
		let gone = false;
		// On the first load the shell has yet to draw the element to measure
		host.updateComplete.then(() => {
			if (!gone && host.mainElement) observer.observe(host.mainElement);
		});
		return () => {
			gone = true;
			observer.disconnect();
			beside.page = beside.withBlade = 0;
		};
	});

	// Just before the next page is drawn, so it opens right and a leave that was called off has closed nothing
	onNavigate(({ from, to }) => {
		if (from?.url.pathname !== to?.url.pathname) pageOpens();
	});

	const path = $derived(page.url.pathname);
	// Invitation links are opened by people who cannot sign in yet, so they get the bare sign-in layout too, and so does confirming it's you, which opens in a small window of its own, and a page someone outside was sent the link of
	const bare = $derived(
		path.startsWith('/login') ||
			path.startsWith('/invite/') ||
			path === '/confirm' ||
			path === '/setup' ||
			path === '/p'
	);

	onMount(() => {
		init();
		// What someone may do can change while the tab is open, usually by an administrator they asked in another one
		const onVisible = () => {
			if (document.visibilityState === 'visible') userProfile.refresh();
		};
		document.addEventListener('visibilitychange', onVisible);
		document.addEventListener('input', settle, { once: true, capture: true });
		return () => {
			document.removeEventListener('visibilitychange', onVisible);
			document.removeEventListener('input', settle, { capture: true });
			notifications.stopPolling();
		};
	});

	async function init() {
		checkingAnonymousMode = true;
		await auth.checkAnonymousMode();
		checkingAnonymousMode = false;

		if ($auth) {
			userProfile.load();
			notifications.startPolling();
		}

		try {
			const response = await fetch('/api/v1/ui/config');
			if (response.ok) {
				const data = await response.json();
				bannerConfig = data.banner;
				encryptionConfigured.set(data.encryption_configured ?? true);
				allowUnencrypted.set(data.allow_unencrypted ?? false);
				signInHosts.set(data.sign_in_hosts ?? []);
				// Nobody can sign in yet, and a token kept from an earlier Marmot at this address is no use here
				const setUpFirst = data.setup_required || (data.setup_page === 'open' && !$auth);
				// Sign-in at an identity provider that failed comes back to /login?error, which the setup page says too
				const failed = path === '/login' && page.url.searchParams.has('error');
				if (setUpFirst && path !== '/setup') goto(resolve(failed ? '/setup?error' : '/setup'));
			}
		} catch (error) {
			console.error('Failed to fetch UI config:', error);
		}
	}

	$effect(() => {
		if (browser && $auth) loadMyAccess();
	});

	// Every page the instance offers is listed to everyone signed in, whatever they may do there, and one they cannot use says so when opened
	const signedIn = $derived(browser && !!$auth);
	const showQuery = $derived(signedIn);
	const showQueryLog = $derived(signedIn);
	const settingsItems = $derived(signedIn ? settingsGroups.flatMap((group) => group.items) : []);
	const showSettings = $derived(signedIn);
	const canManagePlugins = $derived(
		browser && !!$auth && holdsAtRoot($myAccess, 'ingestion:manage')
	);

	// Fetched once per session; a security advisory against a running plugin takes the one banner
	// slot over the server-configured one, since it is the more urgent message.
	$effect(() => {
		if (canManagePlugins) advisoryBanner.load();
	});
	const activeAdvisory = $derived(canManagePlugins ? advisoryBanner.current : undefined);

	// Re-checked on navigation, at most every few minutes, so the dot clears without a reload once things are fixed
	$effect(() => {
		if (showSettings && $myAccess.checked && path) refreshSettingsAttention($myAccess);
	});

	// Asked again on navigation, at most once a minute, so what waits for the viewer shows without opening the page
	$effect(() => {
		if ($auth && path) refreshWaitingChanges();
	});

	// Opening an asset, term, product or saved query puts it on the viewer's Jump back in list on Home
	$effect(() => {
		if (browser && $auth) recordView(viewedItem(page.route.id, page.params, page.url.searchParams));
	});

	$effect(() => {
		if (!browser || checkingAnonymousMode || manualNavigation) return;
		const isOAuthPending = page.url.searchParams.has('oauth_pending');
		if ($auth && path.startsWith('/login') && !isOAuthPending) {
			goto(resolve('/'));
		} else if (!$auth && !bare && !$isAnonymousMode) {
			goto(resolve('/login'));
		}
	});

	async function signOut() {
		// Set before the token is cleared so the redirect-to-login effect does not race the reload below
		manualNavigation = true;
		await auth.signOut();
		userProfile.clear();
		window.location.href = '/';
	}

	type NavId =
		| 'home'
		| 'discover'
		| 'glossary'
		| 'knowledge'
		| 'products'
		| 'query'
		| 'pages'
		| 'insights'
		| 'plugins'
		| 'agents'
		| 'changes'
		| 'audit'
		| 'rules'
		| 'settings'
		| 'account'
		| 'notifications'
		| 'none';

	// The kinds tell a knowledge entry's catalog page apart from any other asset's, so the sidebar can keep Knowledge selected there.
	$effect(() => {
		if ($auth) loadKinds().catch(() => {});
	});

	const current = $derived.by((): NavId => {
		if (path === '/') return 'home';
		const top = path.split('/')[1];
		switch (top) {
			case 'discover':
				// Entries also have a catalog view under Discover; it still belongs to Knowledge.
				return kindOfType(
					decodeURIComponent(path.split('/')[2] ?? '').replace(/-/g, ' '),
					$knowledgeKinds
				)
					? 'knowledge'
					: 'discover';
			case 'search':
			case 'assets':
				return 'discover';
			case 'glossary':
				return 'glossary';
			case 'knowledge':
				return 'knowledge';
			case 'products':
				return 'products';
			case 'query':
				return 'query';
			case 'pages':
				return 'pages';
			case 'insights':
			case 'metrics':
				return 'insights';
			case 'runs':
			case 'pipelines':
			case 'plugins':
				return 'plugins';
			case 'agents':
			case 'tasks':
				return 'agents';
			case 'actions':
				return 'changes';
			case 'query-audit':
				return 'audit';
			case 'asset-rules':
				return 'rules';
			case 'settings':
			case 'teams':
			case 'users':
			case 'roles':
			case 'service-accounts':
			case 'admin':
				return 'settings';
			case 'account':
			case 'profile':
				return 'account';
			case 'notifications':
				return 'notifications';
			default:
				return 'none';
		}
	});

	const navLabel: Record<NavId, () => string> = {
		home: m.nav_home,
		discover: m.nav_discover,
		glossary: m.nav_glossary,
		knowledge: m.nav_knowledge,
		products: m.nav_data_products,
		query: m.nav_query,
		pages: m.nav_pages,
		insights: m.nav_insights,
		plugins: m.nav_runs,
		agents: m.nav_agents,
		changes: m.nav_changes,
		audit: m.nav_query_audit,
		rules: m.nav_asset_rules,
		settings: m.nav_settings,
		account: m.nav_account,
		notifications: m.pagetitle_notifications,
		none: () => ''
	};

	// A page that sets its own crumbs wins; otherwise the crumb is the section the route belongs to
	const crumbs = $derived.by((): Crumb[] => {
		if ($chrome.path === path && $chrome.crumbs) return $chrome.crumbs;
		const label = navLabel[current]();
		return label ? [{ label }] : [];
	});
	// A section and its sub-pages, but not a sibling that shares the prefix: /query is full-bleed, /query-audit is not
	const within = (section: string) => path === section || path.startsWith(`${section}/`);
	// Query is a full-bleed workspace only for someone who may query; anyone else gets a normal page with its title
	const queryWorkspace = $derived(signedIn && auth.hasPermission('assets', 'query'));
	const bleed = $derived(
		($chrome.path === path && $chrome.bleed) ||
			(within('/query') && queryWorkspace) ||
			within('/glossary')
	);

	const title = $derived.by(() => {
		void $locale;
		const names = crumbs.map((c) => c.label).reverse();
		return names.length && current !== 'home' ? `${names.join(' · ')} · Marmot` : 'Marmot';
	});

	const settingsLabel = $derived(
		showSettings && $settingsAttention > 0
			? m.settings_attention_dot({ count: $settingsAttention })
			: ''
	);

	// The palette offers every page the sidebar and the Settings sub-navigation list, from the same definitions, so the two never disagree
	const commands = $derived.by((): PaletteCommand[] => {
		void $locale;
		const list: PaletteCommand[] = [
			{ id: 'home', label: m.nav_home(), icon: 'home', href: '/' },
			{
				id: 'discover',
				label: m.nav_discover(),
				icon: 'travel-explore',
				href: '/discover',
				keywords: ['search', 'browse', 'assets']
			},
			{
				id: 'glossary',
				label: m.nav_glossary(),
				icon: 'menu-book',
				href: '/glossary',
				keywords: ['terms', 'definitions']
			},
			{
				id: 'knowledge',
				label: m.nav_knowledge(),
				icon: 'article',
				href: '/knowledge',
				keywords: ['policy', 'decision', 'runbook', 'brand', 'style', 'design']
			},
			{ id: 'products', label: m.nav_data_products(), icon: 'package-2', href: '/products' }
		];
		if (showQuery)
			list.push({
				id: 'query',
				label: m.nav_query(),
				icon: 'terminal',
				href: '/query',
				keywords: ['sql', 'editor']
			});
		list.push(
			{ id: 'pages', label: m.nav_pages(), icon: 'dashboard', href: '/pages' },
			{ id: 'insights', label: m.nav_insights(), icon: 'insights', href: '/insights' },
			{
				id: 'plugins',
				label: m.nav_runs(),
				icon: 'extension',
				href: '/runs',
				keywords: ['pipelines', 'ingestion', 'runs']
			},
			{
				id: 'agents',
				label: m.nav_agents(),
				icon: 'smart-toy',
				href: '/agents',
				keywords: ['automation', 'schedule', 'alerts', 'results']
			},
			{
				id: 'changes',
				label: m.nav_changes(),
				icon: 'approval',
				href: '/actions',
				keywords: ['approve', 'approvals', 'actions', 'tools', 'waiting']
			}
		);
		if (showQueryLog)
			list.push({ id: 'audit', label: m.nav_query_audit(), icon: 'policy', href: '/query-audit' });
		list.push({ id: 'rules', label: m.nav_asset_rules(), icon: 'rule', href: '/asset-rules' });
		if (showSettings) {
			list.push({
				id: 'settings',
				label: m.nav_settings(),
				icon: 'settings',
				href: '/settings',
				group: m.nav_settings()
			});
			for (const item of settingsItems)
				list.push({
					id: `settings-${item.id}`,
					label: `${m.nav_settings()} › ${item.label()}`,
					icon: mmIcon(item.icon),
					href: item.href,
					group: m.nav_settings(),
					keywords: item.keywords().split(/\s+/)
				});
		}
		if ($auth)
			list.push(
				{
					id: 'account',
					label: m.nav_account(),
					icon: 'account-circle',
					href: '/account',
					group: m.nav_account(),
					keywords: m.account_profile_keywords().split(/\s+/)
				},
				{
					id: 'account-notifications',
					label: `${m.nav_account()} › ${m.pagetitle_notifications()}`,
					icon: 'notifications',
					href: '/account/notifications',
					group: m.nav_account()
				},
				{
					id: 'api-keys',
					label: `${m.nav_account()} › ${m.account_api_keys()}`,
					icon: 'key',
					href: '/account/api-keys',
					group: m.nav_account(),
					keywords: m.account_api_keys_keywords().split(/\s+/)
				}
			);
		return list;
	});

	interface SearchResult {
		/** The catalogue's kinds, or one an edition added (see registerSearchKind). */
		type: 'asset' | 'glossary' | 'team' | 'data_product' | (string & {});
		id: string;
		name: string;
		description?: string;
		metadata?: Record<string, unknown>;
		url: string;
	}

	const kindOf: Record<string, PaletteResult['kind']> = {
		asset: 'asset',
		glossary: 'glossary',
		team: 'team',
		data_product: 'data-product'
	};

	/** Whether the results in the palette are of a search that was cut short, which a line above them says. */
	let cutShort = $state(false);

	const search: PaletteSearch = async (query, signal) => {
		const response = await fetchApi(`/search?q=${encodeURIComponent(query)}&limit=8&part=results`, {
			signal
		});
		// The palette says that the search failed, as nothing found would read as nothing there
		if (!response.ok) throw new Error(`search: ${response.status}`);
		const data: { results?: SearchResult[]; incomplete?: boolean } = await response.json();
		if (data.incomplete && !data.results?.length) throw new Error('search: out of time');
		cutShort = !!data.incomplete;
		return (data.results ?? []).map((r): PaletteResult => {
			const meta = r.metadata ?? {};
			const providers = meta.providers;
			const provider =
				typeof meta.provider === 'string'
					? meta.provider
					: Array.isArray(providers) && typeof providers[0] === 'string'
						? providers[0]
						: undefined;
			// A kind an edition added groups under its own heading, with its own icon
			const added = addedSearchKind(r.type);
			if (added)
				return {
					id: `${r.type}:${r.id}`,
					kind: 'other',
					group: added.pluralLabel(),
					icon: added.icon,
					label: r.name,
					description: r.description,
					href: r.url
				};
			return {
				id: `${r.type}:${r.id}`,
				kind: kindOf[r.type] ?? 'asset',
				label: r.name,
				mrn: typeof meta.mrn === 'string' ? meta.mrn : undefined,
				provider: provider?.toLowerCase(),
				description: r.type === 'asset' ? undefined : r.description,
				href: r.url
			};
		});
	};

	// The palette navigates with location by default; routing through SvelteKit keeps the app loaded
	function onPaletteSelect(e: CustomEvent<{ item: { href?: string; run?: () => void } }>) {
		const href = e.detail?.item?.href;
		if (!href || e.detail.item.run) return;
		e.preventDefault();
		goto(resolve(href as '/'));
	}

	function onSearchAll(e: CustomEvent<{ href?: string; query?: string }>) {
		e.preventDefault();
		const q = e.detail?.query ?? '';
		goto(resolve(`/discover?q=${encodeURIComponent(q)}`));
	}

	function onAvatarSelect(e: CustomEvent<{ value: string }>) {
		const v = e.detail?.value;
		if (v === 'account') goto(resolve('/account'));
		else if (v === 'language') goto(resolve('/account'));
		else if (v === 'sign-out') signOut();
	}

	function onThemeChange(e: CustomEvent<{ theme: 'light' | 'dark' | 'system' }>) {
		e.preventDefault();
		const next = e.detail.theme === 'system' ? 'auto' : e.detail.theme;
		theme.set(next);
		fetchApi('/users/preferences', {
			method: 'PUT',
			body: JSON.stringify({ preferences: { theme: next } })
		}).catch((error) => console.error('Failed to update theme preference:', error));
	}

	// Marmot is there for everyone signed in: whoever can't use it yet is told why in its panel
	$effect(() => {
		if (browser && $auth && !bare) assistant.check();
	});

	// A link to a conversation, such as one from chat, opens it in Marmot's panel once its person is signed in
	$effect(() => {
		if (!browser) return;
		const linked = page.url.searchParams.has('ask');
		if (linked) keepLink(page.url.searchParams.get('ask'));
		if (!$auth || bare) return;
		const id = takeLink();
		if (linked) goto(resolve(withoutLink(page.url) as '/'), { replace: true, reset: false });
		if (id) untrack(() => openLinked(id));
	});

	async function openLinked(id: string) {
		const opened = await assistant.openLinked(id);
		// The session had ended, so the link waits for the next sign-in
		if (!$auth) keepLink(id);
		else if (!opened) toasts.error(m.assistant_error_link_missing());
	}

	let dockWidth = $state(0);
	const askable = $derived(!!$auth && !bare && assistant.offered);

	// Ctrl+J (⌘J on Apple) opens and closes Marmot from anywhere; the shell takes mod+B and the palette mod+K
	function onKeydown(e: KeyboardEvent) {
		if (!askable || e.defaultPrevented || e.altKey || e.shiftKey) return;
		if (e.key.toLowerCase() !== 'j' || !(e.metaKey || e.ctrlKey)) return;
		e.preventDefault();
		assistant.toggle();
	}

	// A question typed in the palette starts a new conversation about the page the person is on, unless Marmot is still answering or can't be asked yet, when it waits in the box
	function onPaletteAsk(e: CustomEvent<{ query: string }>) {
		const text = e.detail?.query?.trim();
		if (!text) return;
		if (assistant.running || !assistant.ready) {
			assistant.draft = text;
			assistant.show();
			return;
		}
		assistant.reset();
		assistant.ask(
			text,
			pageContext(page.route.id, page.params, page.url, crumbs.at(-1)?.label ?? '')
		);
	}

	const themeChoice = $derived($theme === 'auto' ? 'system' : $theme);
	const profileName = $derived($userProfile?.name || $userProfile?.username || '');
</script>

<svelte:head>
	<title>{title}</title>
</svelte:head>

<svelte:window onkeydown={onKeydown} />

<!-- Keyed on the locale so a language change re-renders the shell in place instead of reloading the document -->
{#key $locale}
	{#if bare}
		{@render children()}
	{:else}
		<mm-app-shell
			{bleed}
			class:beside-assistant={askable && assistant.open}
			bind:this={shell}
			assistant-label={m.assistant_name()}
		>
			{#if activeAdvisory}
				<div slot="banner">
					<PluginAdvisoryBanner
						entry={activeAdvisory}
						onDismiss={() => advisoryBanner.dismiss(activeAdvisory?.id ?? '')}
					/>
				</div>
			{:else if bannerConfig}
				<div slot="banner">
					<Banner
						enabled={bannerConfig.enabled}
						dismissible={bannerConfig.dismissible}
						variant={bannerConfig.variant}
						message={bannerConfig.message}
						id={bannerConfig.id}
					/>
				</div>
			{/if}
			<mm-sidebar-nav slot="sidebar" label={m.nav_main_label()}>
				<a slot="header" href={resolve('/')} aria-label="Marmot" class="logo">
					<mm-logo size={24}></mm-logo>
				</a>
				<mm-nav-group label={m.nav_group_catalog()}>
					<mm-nav-item href={resolve('/')} icon="home" current={current === 'home'}>
						{m.nav_home()}
					</mm-nav-item>
					<mm-nav-item
						href={resolve('/discover')}
						icon="travel-explore"
						current={current === 'discover'}
					>
						{m.nav_discover()}
					</mm-nav-item>
					<mm-nav-item
						href={resolve('/glossary/[[id]]', {})}
						icon="menu-book"
						current={current === 'glossary'}
					>
						{m.nav_glossary()}
					</mm-nav-item>
					<mm-nav-item
						href={resolve('/knowledge')}
						icon="article"
						current={current === 'knowledge'}
					>
						{m.nav_knowledge()}
					</mm-nav-item>
					<mm-nav-item
						href={resolve('/products')}
						icon="package-2"
						current={current === 'products'}
					>
						{m.nav_data_products()}
					</mm-nav-item>
				</mm-nav-group>
				<mm-nav-group label={m.nav_group_work()}>
					{#if showQuery}
						<mm-nav-item href={resolve('/query')} icon="terminal" current={current === 'query'}>
							{m.nav_query()}
						</mm-nav-item>
					{/if}
					<mm-nav-item href={resolve('/pages')} icon="dashboard" current={current === 'pages'}>
						{m.nav_pages()}
					</mm-nav-item>
					<mm-nav-item href={resolve('/insights')} icon="insights" current={current === 'insights'}>
						{m.nav_insights()}
					</mm-nav-item>
					<mm-nav-item href={resolve('/agents')} icon="smart-toy" current={current === 'agents'}>
						{m.nav_agents()}
					</mm-nav-item>
				</mm-nav-group>
				<mm-nav-group label={m.nav_group_operate()}>
					<mm-nav-item href={resolve('/runs')} icon="extension" current={current === 'plugins'}>
						{m.nav_runs()}
					</mm-nav-item>
					<mm-nav-item
						href={resolve('/actions')}
						icon="approval"
						current={current === 'changes'}
						attention={$waitingChanges > 0 ? $waitingChanges : undefined}
						attention-label={$waitingChanges > 0
							? m.nav_changes_waiting({ count: $waitingChanges })
							: ''}
					>
						{m.nav_changes()}
					</mm-nav-item>
					{#if showQueryLog}
						<mm-nav-item href={resolve('/query-audit')} icon="policy" current={current === 'audit'}>
							{m.nav_query_audit()}
						</mm-nav-item>
					{/if}
					<mm-nav-item href={resolve('/asset-rules')} icon="rule" current={current === 'rules'}>
						{m.nav_asset_rules()}
					</mm-nav-item>
				</mm-nav-group>
				{#if showSettings}
					<div slot="footer">
						<mm-nav-item
							href={resolve('/settings')}
							icon="settings"
							current={current === 'settings'}
							attention={$settingsAttention > 0 ? $settingsAttention : undefined}
							attention-label={settingsLabel}
						>
							{m.nav_settings()}
						</mm-nav-item>
					</div>
				{/if}
			</mm-sidebar-nav>
			<mm-top-bar
				slot="topbar"
				placeholder={m.nav_search_everything()}
				notifications={!!$auth}
				unread={$auth ? $unreadCount : 0}
				help-href="https://marmotdata.io/docs"
				assistant-label={askable ? m.assistant_open() : ''}
				assistant-open={askable && assistant.open ? true : undefined}
				assistant-shortcut="mod+j"
				onmm-open-search={() => palette?.show()}
				onmm-open-notifications={() => goto(resolve('/notifications'))}
				onmm-toggle-assistant={() => assistant.toggle()}
			>
				{#if askable}
					<mm-logo slot="assistant-icon" variant="mascot" size={20} label=""></mm-logo>
				{/if}
				<!-- A single crumb only repeats the page title under it, so the top bar shows a trail once there is somewhere to go back to; a page without such a title asks for its lone crumb. -->
				{#if crumbs.length > 1 || (crumbs.length === 1 && $chrome.path === path && $chrome.showLoneCrumb)}
					<mm-breadcrumbs slot="start">
						<!-- Keyed by label so a crumb whose name arrives later is a new child, which makes mm-breadcrumbs re-fit instead of keeping the "…" it collapsed to for the placeholder -->
						{#each crumbs as crumb, i (`${i}:${crumb.label}`)}
							<mm-breadcrumb href={i < crumbs.length - 1 ? (crumb.href ?? '') : ''}>
								{crumb.label}
							</mm-breadcrumb>
						{/each}
					</mm-breadcrumbs>
				{/if}
				{#if $auth}
					<mm-avatar-menu
						slot="end"
						name={profileName}
						email={$userProfile?.email ?? ''}
						theme={themeChoice}
						onmm-select={onAvatarSelect}
						onmm-theme-change={onThemeChange}
					></mm-avatar-menu>
				{:else}
					<mm-button slot="end" variant="secondary" size="sm" icon="login" href={resolve('/login')}>
						{m.nav_login()}
					</mm-button>
				{/if}
			</mm-top-bar>
			<mm-command-palette
				bind:this={palette}
				global-shortcut
				search-href="/discover?q={'{query}'}"
				{commands}
				{search}
				class={{ 'cut-short': cutShort }}
				style:--cut-short={JSON.stringify(m.discover_cut_short_line())}
				onmm-query={() => (cutShort = false)}
				ask-label={askable ? m.assistant_open() : ''}
				onmm-select={onPaletteSelect}
				onmm-search-all={onSearchAll}
				onmm-ask={onPaletteAsk}
			>
				{#if askable}
					<mm-logo slot="ask-icon" variant="mascot" size={16} label=""></mm-logo>
				{/if}
			</mm-command-palette>
			<!-- Marmot docks in the shell's assistant column, so the page reflows beside it and it stays open from page to page -->
			{#if askable && assistant.open}
				<div slot="assistant" class="assistant-dock" bind:clientWidth={dockWidth}>
					<AssistantPanel pageTitle={crumbs.at(-1)?.label ?? ''} />
				</div>
			{/if}
			{@render children()}
		</mm-app-shell>
	{/if}
{/key}

<ToastContainer dockWidth={askable && assistant.open ? dockWidth : 0} />

<style>
	/* Beside the open panel a page's @container rules go by its own room. With the panel shut the nearest container is the shell, which is as wide as the window */
	.beside-assistant::part(main) {
		container: page / inline-size;
	}
	/* Not a row of the list, as Enter would then open it instead of the best match */
	mm-command-palette.cut-short::part(listbox)::before {
		content: var(--cut-short);
		display: block;
		padding: var(--space-1) var(--space-4);
		color: var(--mm-text-2);
		font: var(--text-dense);
	}
	.assistant-dock {
		block-size: 100%;
	}
	/* The rail crops a logo slotted straight into it to its "M"; ours sits inside the home link, so it is cropped here */
	:global(mm-sidebar-nav[collapsed]) .logo mm-logo {
		--mm-logo-monogram: 1;
	}
	/* A phone has room for the way back but not for the page's own name as well, which is the heading right under it */
	@media (max-width: 560px) {
		mm-breadcrumb:last-child:not(:first-child) {
			display: none;
		}
		mm-breadcrumb:nth-last-child(2)::part(separator) {
			display: none;
		}
	}
</style>
