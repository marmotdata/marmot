<script lang="ts">
	import '@marmotdata/elements/search-bar.js';
	import '@marmotdata/elements/facet-sidebar.js';
	import '@marmotdata/elements/popularity.js';
	import '@marmotdata/elements/disclosure.js';
	import {
		buildSearch,
		parseSearch,
		type SearchBarField,
		type SearchCondition
	} from '@marmotdata/elements/search-bar.js';
	import type { MmFacetOption } from '@marmotdata/elements/classes/facet-sidebar.js';
	import { untrack } from 'svelte';
	import { MediaQuery, SvelteURLSearchParams } from 'svelte/reactivity';
	import { page, type ReadonlyURLSearchParams } from '$app/state';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { browser } from '$app/env';
	import { fetchApi } from '#lib/api.ts';
	import type { ReplacedBy } from '#lib/assets/types.ts';
	import { auth } from '#lib/stores/auth.ts';
	import { setCrumbs } from '#lib/mm/index.ts';
	import { spanShort } from '#components/schema/columnFacts.ts';
	import { m } from '#lib/paraglide/messages.js';
	import { containedName } from '#lib/lineage/names.ts';
	import { mrnZone, mrnQualifiedName } from '#lib/mrn.ts';
	import { formatRelativeTime } from '#lib/utils/format.ts';
	import type { Asset } from '#lib/assets/types.ts';
	import type { DataProduct } from '#lib/dataproducts/types.ts';
	import AssetBlade from '#components/asset/AssetBlade.svelte';
	import { kindOfType, knowledgeKinds } from '#lib/knowledge/kinds.ts';
	import ProductBlade from '#components/product/ProductBlade.svelte';
	import {
		addedSearchKind,
		addedSearchKinds,
		catalogFields,
		compactNumber,
		kindLabel,
		loadFieldValues,
		loadMetadataFields,
		providerLabel,
		resultKinds,
		typeLabel
	} from '#components/query/catalogSearch.ts';
	import { PROVIDER_ICON_FALLBACK, hasProviderMark, typeIcon } from '@marmotdata/icons';
	import AssetMark from '#components/asset/AssetMark.svelte';
	import { shownTags } from '#lib/utils/tags.ts';

	interface SearchResultMetadata {
		type?: string;
		mrn?: string;
		tags?: string[];
		primary_provider?: string;
		providers?: string[];
		asset_count?: number;
		[key: string]: unknown;
	}

	interface ResultOwner {
		id: string;
		name: string;
		kind: 'user' | 'team';
	}

	interface SearchResult {
		/** The catalogue's kinds, or one an edition added (see registerSearchKind). */
		type: 'asset' | 'glossary' | 'team' | 'data_product' | (string & {});
		id: string;
		name: string;
		description?: string;
		metadata?: SearchResultMetadata;
		url: string;
		rank: number;
		updated_at?: string;
		owners?: ResultOwner[];
		popularity?: number;
		row_count?: number;
		column_count?: number;
		partitions?: number;
		span?: { column: string; first: string; last: string };
		replaced?: ReplacedBy;
		matched_column?: string;
		matched_comment?: string;
		matched_passage?: { text: string; source: string; updated_at: string };
		stale?: boolean;
		linked_asset_count?: number;
		asset_count?: number;
		member_count?: number;
	}

	interface FacetValue {
		value: string;
		count: number;
		/** Whether the count is of the first matches only, or not known when it is 0. */
		at_least?: boolean;
	}

	interface OwnerFacetValue extends FacetValue {
		label: string;
		kind: 'user' | 'team';
	}

	interface Facets {
		types: Record<string, number>;
		/** The kinds of which more may match than their count, or some may when they have none. */
		types_at_least?: string[];
		asset_types: FacetValue[];
		providers: FacetValue[];
		tags: FacetValue[];
		owners: OwnerFacetValue[];
	}

	type Sort = 'relevance' | 'popular' | 'updated' | 'name';
	const SORTS: Sort[] = ['relevance', 'popular', 'updated', 'name'];

	interface SearchResponse {
		results: SearchResult[];
		total: number;
		facets: Facets;
		documents_searched?: 'some' | 'none';
		/** Whether more may match than the total. */
		total_at_least?: boolean;
		incomplete?: boolean;
	}

	/** The filters Discover keeps in its own URL params, read and written by the facets as well as the search bar. */
	interface Filters {
		q: string;
		kinds: string[];
		types: string[];
		providers: string[];
		tags: string[];
		/** User and team IDs; owners match assets, glossary terms and data products, so they never narrow the kinds. */
		owners: string[];
	}

	const ALL_KINDS: string[] = resultKinds();
	const PAGE_SIZE = 20;

	setCrumbs([{ label: m.discover_heading() }]);

	const canManageAssets = $derived(auth.hasPermission('assets', 'manage'));
	const canAddPlugins = $derived(auth.hasPermission('ingestion', 'manage'));

	let filters = $state<Filters>({
		q: '',
		kinds: [],
		types: [],
		providers: [],
		tags: [],
		owners: []
	});
	let sort = $state<Sort>('relevance');
	let currentPage = $state(1);
	let barValue = $state('');
	let results = $state<SearchResult[]>([]);
	/** How many match, unknown while they are counted. */
	let total = $state<number | undefined>(0);
	let totalAtLeast = $state(false);
	/** Whether the counts beside the list are still on their way. */
	let counting = $state(false);
	let uncounted = $state(false);
	let countLine = $state<HTMLElement>();
	/** Whether a document with the words searched for may be missing, as not all were looked at. */
	let unread = $state<SearchResponse['documents_searched']>();
	let incomplete = $state(false);
	let facets = $state<Facets>({
		types: {},
		asset_types: [],
		providers: [],
		tags: [],
		owners: []
	});
	let loading = $state(true);
	let loaded = $state(false);
	let error = $state<{ status: number; message: string } | null>(null);
	let draftCount = $state<number | undefined>(undefined);
	let selectedAsset = $state<Asset | null>(null);
	let selectedProduct = $state<DataProduct | null>(null);

	let lastSearch: string | null = null;
	let request = 0;
	/** The filters that the counts shown are of. */
	let countedFor = '';
	let typingTimer: ReturnType<typeof setTimeout> | undefined;
	let draftTimer: ReturnType<typeof setTimeout> | undefined;

	/** Kinds narrowed below "everything", which is what the backend does when none are given. */
	const narrowed = (kinds: string[]) => kinds.length > 0 && kinds.length < ALL_KINDS.length;

	// Facet-backed conditions in the bar: plain "is" conditions on these fields live in the URL params rather than in q, so the tokens and the facets edit one set of filters.
	const FACET_FIELDS = {
		kind: 'kinds',
		type: 'types',
		provider: 'providers',
		tag: 'tags'
	} as const;

	function facetConditions(f: Filters): SearchCondition[] {
		const out: SearchCondition[] = [];
		if (narrowed(f.kinds)) out.push({ field: 'kind', operator: '=', values: f.kinds });
		if (f.types.length) out.push({ field: 'type', operator: '=', values: f.types });
		if (f.providers.length) out.push({ field: 'provider', operator: '=', values: f.providers });
		if (f.tags.length) out.push({ field: 'tag', operator: '=', values: f.tags });
		return out;
	}

	/** The search bar's query: q plus the facet filters as tokens. */
	function compose(f: Filters): string {
		const extra = facetConditions(f);
		const parsed = parseSearch(f.q);
		if (parsed)
			return buildSearch({ text: parsed.text, conditions: [...parsed.conditions, ...extra] });
		const rest = buildSearch({ text: '', conditions: extra });
		return rest ? `(${f.q}) AND ${rest}` : f.q;
	}

	/** Splits the bar's query back into q and the facet filters. A query the tokens cannot show stays whole in q, since the backend reads kind, type, provider and tag there too, as do wildcard values the facets cannot hold. Owners have no token, so they carry over. */
	function decompose(value: string): Filters {
		const f: Filters = {
			q: value.trim(),
			kinds: [],
			types: [],
			providers: [],
			tags: [],
			owners: [...filters.owners]
		};
		const parsed = parseSearch(value);
		if (!parsed) return f;
		const rest: SearchCondition[] = [];
		for (const c of parsed.conditions) {
			const key = FACET_FIELDS[c.field as keyof typeof FACET_FIELDS];
			if (key && c.operator === '=' && !c.values.some((v) => v.includes('*'))) {
				for (const v of c.values) if (!f[key].includes(v)) f[key].push(v);
			} else rest.push(c);
		}
		f.q = buildSearch({ text: parsed.text, conditions: rest });
		return f;
	}

	function readParams(params: ReadonlyURLSearchParams) {
		const list = (key: string) => params.get(key)?.split(',').filter(Boolean) ?? [];
		filters = {
			q: params.get('q') ?? '',
			kinds: list('kind'),
			types: list('types'),
			providers: list('providers'),
			tags: list('tags'),
			owners: list('owner')
		};
		const s = params.get('sort') as Sort | null;
		sort = s && SORTS.includes(s) ? s : 'relevance';
		currentPage = Math.max(1, parseInt(params.get('page') ?? '1', 10) || 1);
	}

	function searchParams(f: Filters, offset: number, limit: number): URLSearchParams {
		const params = new SvelteURLSearchParams({ limit: String(limit), offset: String(offset) });
		if (f.q) params.append('q', f.q);
		for (const kind of f.kinds.length ? f.kinds : ALL_KINDS) params.append('types[]', kind);
		// Asset filters only apply while assets are among the kinds, as before.
		if (!f.kinds.length || f.kinds.includes('asset')) {
			if (f.types.length) params.append('asset_types', f.types.join(','));
			if (f.providers.length) params.append('providers', f.providers.join(','));
			if (f.tags.length) params.append('tags', f.tags.join(','));
		}
		if (f.owners.length) params.append('owner', f.owners.join(','));
		if (sort !== 'relevance') params.append('sort', sort);
		return params;
	}

	// Follow the URL: the first load, back and forward, and links into Discover from elsewhere.
	$effect(() => {
		const search = page.url.search;
		untrack(() => {
			if (search === lastSearch) return;
			lastSearch = search;
			readParams(page.url.searchParams);
			barValue = compose(filters);
			if (browser) fetchResults();
		});
	});

	/** Whether a search that found something ran out of time before it had counted what it matches. */
	function lacksCounts(data: SearchResponse) {
		return (
			!!data.incomplete && !!data.results?.length && !Object.keys(data.facets?.types ?? {}).length
		);
	}

	function showCounts(data: SearchResponse, of: string) {
		total = data.total ?? 0;
		totalAtLeast = !!data.total_at_least;
		facets = {
			types: data.facets?.types ?? {},
			types_at_least: data.facets?.types_at_least ?? [],
			asset_types: data.facets?.asset_types ?? [],
			providers: data.facets?.providers ?? [],
			tags: data.facets?.tags ?? [],
			owners: data.facets?.owners ?? []
		};
		countedFor = of;
	}

	// Lets go of the height that the filters above the list are kept at, once the list is below what can be seen
	$effect(() => {
		if (!held || !list) return;
		const seen = new IntersectionObserver(([entry]) => {
			if (!entry.isIntersecting && entry.boundingClientRect.top > 0) held = 0;
		});
		seen.observe(list);
		return () => seen.disconnect();
	});

	/** Counts what the filters match, after the page is asked for. Without an answer the page and the lists of filters stand, without counts. */
	async function fetchCounts(id: number, of: string) {
		counting = true;
		uncounted = false;
		const params = searchParams(filters, 0, 1);
		params.append('part', 'counts');
		try {
			const response = await fetchApi(`/search?${params}`);
			if (id !== request) return;
			if (!response.ok) throw new Error(`search: ${response.status}`);
			const data: SearchResponse = await response.json();
			if (id !== request) return;
			if (lacksCounts(data)) throw new Error('search: out of time');
			// Fewer filters than before would pull up a list that stands below them
			held = stacked ? (filterColumn?.offsetHeight ?? 0) : 0;
			showCounts(data, of);
		} catch (e) {
			console.error('Error counting results:', e);
			if (id === request) uncounted = true;
		} finally {
			if (id === request) counting = false;
		}
	}

	async function fetchResults() {
		const id = ++request;
		loading = true;
		error = null;
		const params = searchParams(filters, (currentPage - 1) * PAGE_SIZE, PAGE_SIZE);
		const of = JSON.stringify(filters);
		// Counting what a filter matches in a large catalog takes far longer than its first page. Another page or order of the same matches has the counts already
		const countsApart =
			!filters.q &&
			filters.types.length +
				filters.providers.length +
				filters.tags.length +
				filters.owners.length >
				0;
		if (countsApart) params.append('part', 'results');
		counting = uncounted = false;
		if (countsApart && of !== countedFor) {
			total = undefined;
			countedFor = '';
			fetchCounts(id, of);
		}
		try {
			const response = await fetchApi(`/search?${params}`);
			if (id !== request) return;
			if (!response.ok) {
				const data = await response.json().catch(() => ({}));
				error = { status: response.status, message: data.error || m.discover_error_generic() };
				return;
			}
			const data: SearchResponse = await response.json();
			if (id !== request) return;
			results = data.results ?? [];
			unread = data.documents_searched;
			incomplete = !!data.incomplete;
			if (lacksCounts(data)) {
				uncounted = true;
				total = undefined;
				countedFor = '';
			} else if (!countsApart) showCounts(data, of);
		} catch (e) {
			if (id !== request) return;
			error = { status: 0, message: e instanceof Error ? e.message : m.discover_error_unknown() };
		} finally {
			if (id === request) {
				loading = false;
				loaded = true;
			}
		}
	}

	function updateURL() {
		const params = new SvelteURLSearchParams();
		if (filters.q) params.set('q', filters.q);
		if (filters.kinds.length) params.set('kind', filters.kinds.join(','));
		if (filters.types.length) params.set('types', filters.types.join(','));
		if (filters.providers.length) params.set('providers', filters.providers.join(','));
		if (filters.tags.length) params.set('tags', filters.tags.join(','));
		if (filters.owners.length) params.set('owner', filters.owners.join(','));
		if (sort !== 'relevance') params.set('sort', sort);
		if (currentPage > 1) params.set('page', String(currentPage));
		const qs = params.toString();
		lastSearch = qs ? `?${qs}` : '';
		goto(resolve(qs ? `/discover?${qs}` : '/discover'), {
			replace: true,
			reset: false
		});
	}

	function apply(next: Filters, page = 1) {
		filters = next;
		currentPage = page;
		updateURL();
		fetchResults();
	}

	// Typing fires on every key, so wait for a pause; tokens, facets and Enter apply at once.
	function onBarInput(value: string) {
		barValue = value;
		clearTimeout(typingTimer);
		typingTimer = setTimeout(() => apply(decompose(value)), 300);
	}

	function onBarSearch() {
		clearTimeout(typingTimer);
		apply(decompose(barValue));
	}

	function onDraft(value: string) {
		clearTimeout(draftTimer);
		draftTimer = setTimeout(async () => {
			try {
				const res = await fetchApi(`/search?${searchParams(decompose(value), 0, 1)}`);
				const counted: SearchResponse | undefined = res.ok ? await res.json() : undefined;
				draftCount = counted?.total_at_least ? undefined : counted?.total;
			} catch {
				draftCount = undefined;
			}
		}, 300);
	}

	function onFacets(selected: Record<string, string[]>) {
		const next: Filters = {
			q: filters.q,
			kinds: selected.kind ?? [],
			types: selected.type ?? filters.types,
			providers: selected.provider ?? filters.providers,
			tags: selected.tags ?? filters.tags,
			owners: selected.owner ?? filters.owners
		};
		// Picking an asset filter narrows to assets, as the old filters did, so other kinds do not pass through unfiltered.
		const addedAssetFilter =
			next.types.length > filters.types.length ||
			next.providers.length > filters.providers.length ||
			next.tags.length > filters.tags.length;
		if (addedAssetFilter && !narrowed(next.kinds)) next.kinds = ['asset'];
		if (narrowed(next.kinds) === false) next.kinds = [];
		barValue = compose(next);
		apply(next);
	}

	function clearFilters() {
		const next: Filters = { q: '', kinds: [], types: [], providers: [], tags: [], owners: [] };
		barValue = '';
		apply(next);
	}

	function onSort(value: string) {
		if (!SORTS.includes(value as Sort) || value === sort) return;
		sort = value as Sort;
		apply(filters);
	}

	async function openAsset(id: string) {
		try {
			const response = await fetchApi(`/assets/${id}`);
			if (response.ok) {
				selectedProduct = null;
				selectedAsset = await response.json();
			}
		} catch (err) {
			console.error('Error loading asset:', err);
		}
	}

	async function openProduct(id: string) {
		try {
			const response = await fetchApi(`/products/${id}`);
			if (response.ok) {
				const product: DataProduct = await response.json();
				product.tags = product.tags || [];
				product.owners = product.owners || [];
				product.rules = product.rules || [];
				selectedAsset = null;
				selectedProduct = product;
			}
		} catch (err) {
			console.error('Error loading data product:', err);
		}
	}

	/** Plain clicks open the preview; modified clicks keep the link's own behaviour, such as a new tab. */
	function preview(e: MouseEvent, open: () => void) {
		if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
		e.preventDefault();
		open();
	}

	function providerOf(r: SearchResult): string {
		return r.metadata?.primary_provider || r.metadata?.providers?.[0] || '';
	}

	function ownerNames(r: SearchResult): string {
		return (r.owners ?? [])
			.map((o) => o.name)
			.filter(Boolean)
			.join(', ');
	}

	const shortened = (text: string) => (text.length > 80 ? `${text.slice(0, 79).trimEnd()}…` : text);

	/** What a result is about, and the passage of a document that a search found it by, with where and when it was read. */
	function explained(r: SearchResult): string {
		const p = r.matched_passage;
		const quoted = p && `${p.text} (${p.source}, ${formatRelativeTime(p.updated_at)})`;
		return r.matched_comment ?? [r.description, quoted].filter(Boolean).join('\n\n');
	}

	/** One quiet caption per row, as plain text separated by dots: what it is, its size, who owns it and its tags for assets, and the count that matters for each other kind. */
	function caption(r: SearchResult): string {
		const parts: string[] = [];
		if (r.type === 'asset') {
			if (r.metadata?.type) parts.push(typeLabel(r.metadata.type));
			const providers = r.metadata?.providers ?? [];
			if (providers.length) parts.push(providers.map(providerLabel).join(', '));
			// The zone tells two systems of one technology apart, and the qualified name tells apart same-named tables
			const zone = mrnZone(r.metadata?.mrn);
			if (zone) parts.push(zone);
			const qualified = mrnQualifiedName(r.metadata?.mrn);
			if (qualified && qualified !== r.name.toLowerCase()) parts.push(qualified);
			if (r.replaced?.confirmed) parts.push(m.discover_result_replaced({ name: r.replaced.name }));
			if (r.matched_comment) parts.push(shortened(r.matched_comment));
			if (r.matched_passage) parts.push(r.matched_passage.text);
			// The column a search matched says more than how many there are
			if (r.matched_column)
				parts.push(m.discover_result_matched_column({ name: r.matched_column }));
			// So does what period the rows are about, which people open one table after another to find
			else if (r.span) parts.push(spanShort(r.span));
			else if (r.column_count) parts.push(m.discover_result_columns({ count: r.column_count }));
			if (r.partitions) parts.push(containedName(r.partitions, 'partition'));
			if (r.row_count)
				parts.push(
					m.discover_result_rows({ count: r.row_count, rows: compactNumber(r.row_count) })
				);
			parts.push(ownerNames(r));
			parts.push(...shownTags(r.metadata?.tags).filter((t) => t !== 'pii' && t !== 'certified'));
			if (r.updated_at)
				parts.push(m.discover_result_updated({ when: formatRelativeTime(r.updated_at) }));
		} else {
			parts.push(kindLabel(r.type));
			if (r.type === 'glossary') {
				parts.push(ownerNames(r));
				if (r.linked_asset_count !== undefined)
					parts.push(m.discover_result_linked_assets({ count: r.linked_asset_count }));
			} else if (r.type === 'data_product') {
				parts.push(ownerNames(r));
				const count = r.asset_count ?? r.metadata?.asset_count;
				if (count !== undefined) parts.push(m.discover_result_assets({ count }));
			} else if (r.type === 'team') {
				if (r.member_count !== undefined)
					parts.push(m.discover_result_members({ count: r.member_count }));
				if (r.asset_count !== undefined)
					parts.push(m.discover_result_assets({ count: r.asset_count }));
			}
		}
		return parts.filter(Boolean).join(' · ');
	}

	/** mm-popularity draws one to four bars; an asset nobody viewed recently shows none. */
	function popularityLevel(r: SearchResult): 1 | 2 | 3 | 4 | null {
		const level = Math.round(r.popularity ?? 0);
		return level >= 1 ? (Math.min(level, 4) as 1 | 2 | 3 | 4) : null;
	}

	const kindIcons: Record<string, string> = {
		glossary: 'menu-book',
		team: 'groups',
		data_product: 'package-2'
	};

	let showAssetFacets = $derived(!filters.kinds.length || filters.kinds.includes('asset'));
	let hasFilters = $derived(
		narrowed(filters.kinds) ||
			filters.types.length > 0 ||
			filters.providers.length > 0 ||
			filters.tags.length > 0 ||
			filters.owners.length > 0
	);
	// Where the filters no longer fit beside the results they fold away, so that the results come first. Ask Marmot takes its room from the page and not from the window
	const narrow = new MediaQuery('max-width: 960px', false);
	let room = $state(0);
	let stacked = $derived(narrow.current || (room > 0 && room <= 640));
	let filterColumn = $state<HTMLElement>();
	let list = $state<HTMLElement>();
	let held = $state(0);
	let filterCount = $derived(
		(narrowed(filters.kinds) ? filters.kinds.length : 0) +
			filters.types.length +
			filters.providers.length +
			filters.tags.length +
			filters.owners.length
	);
	let firstRun = $derived(loaded && !loading && !error && total === 0 && !filters.q && !hasFilters);

	let fields = $derived<SearchBarField[]>(
		catalogFields({
			types: facets.asset_types.map((f) => f.value),
			providers: facets.providers.map((f) => f.value),
			tags: facets.tags.map((f) => f.value)
		})
	);

	/** A count as it is shown beside a filter, where one of other filters is left out until the new one is there, and one of the first matches only for good. */
	const shown = (count: number, atLeast?: boolean) =>
		total === undefined || atLeast ? undefined : count;
	const ofKind = (kind: string) =>
		shown(facets.types[kind] ?? 0, facets.types_at_least?.includes(kind));

	let kindOptions = $derived<MmFacetOption[]>([
		{
			value: 'asset',
			label: m.discover_facet_assets(),
			icon: 'database',
			count: ofKind('asset')
		},
		{
			value: 'data_product',
			label: m.discover_facet_products(),
			icon: 'package-2',
			count: ofKind('data_product')
		},
		{
			value: 'glossary',
			label: m.discover_facet_terms(),
			icon: 'menu-book',
			count: ofKind('glossary')
		},
		{
			value: 'team',
			label: m.discover_facet_teams(),
			icon: 'groups',
			count: ofKind('team')
		},
		// Kinds an edition added show only once something of theirs matches, so a catalogue without any is not offered an empty filter
		...addedSearchKinds()
			.filter(
				(k) =>
					(facets.types[k.value] ?? 0) > 0 ||
					facets.types_at_least?.includes(k.value) ||
					filters.kinds.includes(k.value)
			)
			.map((k) => ({
				value: k.value,
				label: k.pluralLabel(),
				icon: k.icon,
				count: ofKind(k.value)
			}))
	]);
	let typeOptions = $derived<MmFacetOption[]>(
		// Knowledge kinds carry their own icons, so policies and decisions read apart from tables; other types take the shared type icon.
		facets.asset_types.map((f) => ({
			value: f.value,
			label: typeLabel(f.value),
			icon: kindOfType(f.value, $knowledgeKinds)?.icon ?? typeIcon(f.value),
			count: shown(f.count, f.at_least)
		}))
	);
	let providerOptions = $derived<MmFacetOption[]>(
		facets.providers.map((f) => ({
			value: f.value,
			label: providerLabel(f.value),
			...(hasProviderMark(f.value)
				? { provider: f.value.toLowerCase() }
				: { icon: PROVIDER_ICON_FALLBACK }),
			count: shown(f.count, f.at_least)
		}))
	);
	let tagOptions = $derived<MmFacetOption[]>(
		facets.tags.map((f) => ({ value: f.value, label: f.value, count: shown(f.count, f.at_least) }))
	);
	// Owners already picked stay listed even when the counts no longer return them, so they can be cleared.
	let ownerOptions = $derived<MmFacetOption[]>([
		...facets.owners.map((f) => ({
			value: f.value,
			label: f.label || f.value,
			icon: f.kind === 'team' ? 'groups' : 'person',
			count: shown(f.count, f.at_least)
		})),
		...filters.owners
			.filter((id) => !facets.owners.some((f) => f.value === id))
			.map((id) => ({ value: id, label: id }))
	]);
</script>

{#snippet facetGroups()}
	<div
		class="filters"
		bind:this={filterColumn}
		style:min-block-size={held && stacked ? `${held}px` : undefined}
	>
		<mm-facet-sidebar
			heading={m.discover_filters_heading()}
			hide-applied
			onmm-filter-change={(e: CustomEvent<{ facets: Record<string, string[]> }>) =>
				onFacets(e.detail.facets)}
		>
			<mm-facet
				name="kind"
				label={m.discover_kind_heading()}
				options={kindOptions}
				value={narrowed(filters.kinds) ? filters.kinds : []}
			></mm-facet>
			{#if showAssetFacets}
				<mm-facet
					name="type"
					label={m.common_type()}
					options={typeOptions}
					value={filters.types}
					collapsed={loaded && !counting && typeOptions.length === 0}
				></mm-facet>
				<mm-facet
					name="provider"
					label={m.discover_field_provider()}
					options={providerOptions}
					value={filters.providers}
					collapsed={loaded && !counting && providerOptions.length === 0}
				></mm-facet>
				<mm-facet
					name="tags"
					label={m.common_tags()}
					options={tagOptions}
					value={filters.tags}
					collapsed={loaded && !counting && tagOptions.length === 0}
				></mm-facet>
			{/if}
			<mm-facet
				name="owner"
				label={m.discover_facet_owner()}
				options={ownerOptions}
				value={filters.owners}
				collapsed={filters.owners.length === 0}
			></mm-facet>
		</mm-facet-sidebar>
	</div>
{/snippet}

<svelte:head>
	<title>{m.discover_page_title()}</title>
</svelte:head>

<div class="mm-stack" style="--mm-gap: var(--space-5)">
	<mm-page-header compact heading={m.discover_heading()}>
		{#if canManageAssets}
			<mm-button slot="actions" variant="secondary" icon="add" href={resolve('/assets/new')}>
				{m.discover_new_asset_button()}
			</mm-button>
		{:else}
			<!-- Shown disabled rather than hidden, so people without access can see the action exists (R-UI-3) -->
			<span slot="actions">
				<span id="discover-new-asset">
					<mm-button variant="secondary" icon="add" disabled>
						{m.discover_new_asset_button()}
					</mm-button>
				</span>
				<mm-tooltip for="discover-new-asset">{m.common_no_access_tooltip()}</mm-tooltip>
			</span>
		{/if}
	</mm-page-header>

	{#if firstRun}
		<mm-empty-state
			heading={m.discover_firstrun_heading()}
			description={m.discover_firstrun_description()}
			seed={2}
		>
			{#if canAddPlugins}
				<mm-button
					slot="action"
					variant="primary"
					icon="extension"
					href={resolve('/pipelines/new')}
				>
					{m.discover_firstrun_add_plugin()}
				</mm-button>
			{/if}
		</mm-empty-state>
		<section
			class="mm-stack mm-measure"
			style="--mm-gap: var(--space-2); margin-inline: auto; width: 100%"
			aria-labelledby="other-ways"
		>
			<mm-heading id="other-ways" level={2} variant="panel-title">
				{m.discover_firstrun_other_ways()}
			</mm-heading>
			<mm-list aria-label={m.discover_firstrun_other_ways()}>
				<mm-list-item
					href="https://marmotdata.io/docs/open-lineage"
					target="_blank"
					secondary={m.discover_firstrun_openlineage_hint()}
				>
					<mm-icon slot="start" name="conversion-path" aria-hidden="true"
					></mm-icon>{m.discover_firstrun_openlineage()}
				</mm-list-item>
				<mm-list-item
					href="https://marmotdata.io/docs/Populating/CLI"
					target="_blank"
					secondary={m.discover_firstrun_cli_hint()}
				>
					<mm-icon slot="start" name="terminal" aria-hidden="true"
					></mm-icon>{m.discover_firstrun_cli()}
				</mm-list-item>
				{#if canManageAssets}
					<mm-list-item href={resolve('/assets/new')} secondary={m.discover_firstrun_manual_hint()}>
						<mm-icon slot="start" name="edit-note" aria-hidden="true"
						></mm-icon>{m.discover_firstrun_manual()}
					</mm-list-item>
				{/if}
			</mm-list>
		</section>
	{:else}
		<mm-search-bar
			label={m.discover_search_label()}
			placeholder={m.discover_search_placeholder()}
			value={barValue}
			{fields}
			loadFields={loadMetadataFields}
			loadValues={loadFieldValues}
			draft-count={draftCount}
			onmm-input={(e: CustomEvent<{ value: string }>) => onBarInput(e.detail.value)}
			onmm-search={onBarSearch}
			onmm-draft={(e: CustomEvent<{ value: string }>) => onDraft(e.detail.value)}
		></mm-search-bar>

		<div class="mm-split mm-split--sidebar" class:stacked bind:clientWidth={room}>
			{#if stacked}
				<mm-disclosure
					class="folded"
					summary={filterCount
						? m.discover_filters_count({ count: filterCount })
						: m.discover_filters_heading()}
				>
					{@render facetGroups()}
				</mm-disclosure>
			{:else}
				{@render facetGroups()}
			{/if}

			<section
				bind:this={list}
				aria-label={m.discover_results_label()}
				class="mm-stack"
				style="--mm-gap: var(--space-4); min-width: 0"
			>
				{#if error}
					{#if error.status === 400}
						<mm-callout tone="warning" heading={m.discover_error_query_heading()}>
							{m.discover_error_invalid_query()}
						</mm-callout>
					{:else}
						<mm-callout tone="danger" heading={m.discover_error_heading()}>
							{error.status === 503
								? m.discover_empty_incomplete_description()
								: error.status >= 500
									? m.discover_error_server()
									: error.message}
							<mm-button
								slot="actions"
								size="sm"
								variant="secondary"
								icon="refresh"
								onclick={fetchResults}
							>
								{m.discover_try_again()}
							</mm-button>
						</mm-callout>
					{/if}
				{:else if loaded && !loading && results.length === 0}
					<mm-empty-state
						heading={incomplete
							? m.discover_empty_incomplete_heading()
							: unread
								? m.discover_empty_unread_heading()
								: m.discover_empty_heading()}
						description={incomplete
							? m.discover_empty_incomplete_description()
							: unread === 'some'
								? m.discover_empty_unread_description()
								: unread
									? m.discover_empty_no_documents_description()
									: m.discover_empty_description()}
						seed={5}
					>
						{#if hasFilters}
							<mm-button
								slot="action"
								variant="secondary"
								icon="filter-list"
								onclick={clearFilters}
							>
								{m.discover_clear_filters()}
							</mm-button>
						{/if}
					</mm-empty-state>
				{:else}
					<div class="mm-cluster mm-cluster--between counted">
						<mm-text
							variant="dense"
							tone="secondary"
							role="status"
							tabindex="-1"
							bind:this={countLine}
						>
							{#if loaded && counting}
								<mm-skeleton loading shape="text" count={1} style="width: 6rem"></mm-skeleton>
							{:else if uncounted}
								{m.discover_uncounted()}
								<mm-button
									size="sm"
									variant="text"
									onclick={() => {
										// The button goes, and the focus with it if it stays there
										countLine?.focus();
										fetchCounts(request, JSON.stringify(filters));
									}}
								>
									{m.discover_try_again()}
								</mm-button>
							{:else}
								{loaded && total !== undefined
									? (totalAtLeast ? m.discover_results_count_at_least : m.discover_results_count)({
											count: total
										})
									: ''}
							{/if}
						</mm-text>
						<mm-select
							label={m.discover_sort_label()}
							hide-label
							value={sort}
							style="flex: 0 1 12rem; min-inline-size: 0"
							onmm-change={(e: CustomEvent<{ value: string }>) => onSort(e.detail.value)}
						>
							<mm-option value="relevance">{m.discover_sort_relevance()}</mm-option>
							<mm-option value="popular">{m.discover_sort_popular()}</mm-option>
							<mm-option value="updated">{m.discover_sort_updated()}</mm-option>
							<mm-option value="name">{m.discover_sort_name()}</mm-option>
						</mm-select>
					</div>
					{#if incomplete && !loading}
						<mm-text variant="dense" tone="secondary" role="status">
							{m.discover_cut_short()}
						</mm-text>
					{/if}
					<mm-skeleton loading={loading && !results.length} shape="table-row" count={8}>
						<mm-list class="results" aria-label={m.discover_results_label()} aria-busy={loading}>
							{#each results as r (r.type + r.id)}
								<mm-list-item
									href={resolve(r.url as '/')}
									title={explained(r)}
									secondary={caption(r)}
									selected={selectedAsset?.id === r.id || selectedProduct?.id === r.id}
									onclick={(e: MouseEvent) =>
										r.type === 'asset'
											? preview(e, () => openAsset(r.id))
											: r.type === 'data_product'
												? preview(e, () => openProduct(r.id))
												: undefined}
								>
									<span slot="start" class="lead">
										{#if r.type === 'asset' && providerOf(r)}
											<AssetMark asset={{ type: r.metadata?.type, provider: providerOf(r) }} />
										{:else}
											<mm-icon
												name={kindIcons[r.type] ?? addedSearchKind(r.type)?.icon ?? 'database'}
												size={20}
												aria-hidden="true"
											></mm-icon>
										{/if}
									</span>
									{r.name}
									{#if r.metadata?.tags?.includes('pii')}
										<mm-tag slot="badges" variant="pii"></mm-tag>
									{/if}
									{#if r.metadata?.tags?.includes('certified')}
										<mm-tag slot="badges" variant="certified"></mm-tag>
									{/if}
									{#if r.stale}
										<mm-status-pill slot="badges" state="stale"></mm-status-pill>
									{/if}
									{#if r.type === 'asset' && popularityLevel(r)}
										<mm-popularity slot="end" level={popularityLevel(r)}></mm-popularity>
									{/if}
								</mm-list-item>
							{/each}
						</mm-list>
					</mm-skeleton>
					{#if total === undefined ? currentPage > 1 || results.length === PAGE_SIZE : total > PAGE_SIZE}
						<mm-pagination
							{total}
							has-next={results.length === PAGE_SIZE}
							page-size={PAGE_SIZE}
							page={currentPage}
							label={m.discover_pagination_label()}
							onmm-page-change={(e: CustomEvent<{ page: number }>) => apply(filters, e.detail.page)}
						></mm-pagination>
					{/if}
				{/if}
			</section>
		</div>
	{/if}
</div>

{#if selectedAsset}
	<AssetBlade bind:asset={selectedAsset} onClose={() => (selectedAsset = null)} />
{/if}

{#if selectedProduct}
	<ProductBlade bind:product={selectedProduct} onClose={() => (selectedProduct = null)} />
{/if}

<style>
	.results {
		border-block: 1px solid var(--mm-rule);
	}
	/* The browser keeps in place what the reader looks at, which is to be the list and not a filter that moves when others are left out */
	.filters {
		overflow-anchor: none;
		min-width: 0;
	}
	/* On one line whatever it says, as a second one would move the list */
	.counted {
		flex-wrap: nowrap;
	}
	.counted mm-text {
		outline: none;
		white-space: nowrap;
	}
	.stacked {
		grid-template-columns: minmax(0, 1fr);
	}
	/* The button that opens the filters names them already; what the group is called stays for screen readers and for focus */
	.folded mm-facet-sidebar::part(heading) {
		position: absolute;
		clip-path: inset(50%);
	}
	.lead {
		display: inline-flex;
	}
</style>
