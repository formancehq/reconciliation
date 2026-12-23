'use client'

// The Reconciliation User Guide.
//
// Ported verbatim from the console shell's reconcile guide sections
// (draft-formance-poc apps/web/components/guide/v3/content.tsx) when
// reconciliation was retrofitted as a standalone, self-serving module — only the
// presentation primitives were translated (Section/KeyValueTable/link/h3 →
// Section/GuideTable/AppLink/SubHeading). Rendered by ./guide-shell.

import * as React from 'react'
import { Scale, ListChecks, History, Bell } from 'lucide-react'
import { Section, SubHeading, P, Callout, GuideTable, AppLink, Code } from './primitives'

export interface GuideSection {
	id: string
	group: string
	label: string
	icon: React.ReactNode
	render: () => React.ReactNode
}

export const DEFAULT_SECTION = 'overview'

export const GUIDE_SECTIONS: GuideSection[] = [
	{
		id: 'overview',
		group: 'Reconciliation',
		label: 'Reconcile',
		icon: <Scale className="size-4" aria-hidden />,
		render: () => (
			<Section
				id="overview"
				eyebrow="Reconciliation"
				title="Reconcile"
				intro="Reconciliation watches the balances and relationships that must always hold across your ledgers, records every check it runs, flags the ones that break, and helps you resolve or accept each break. It is a business process (observe, detect, resolve), not only a rules engine."
			>
				<SubHeading id="v3-rec-where">Where it lives</SubHeading>
				<P>
					Open <strong>Reconcile</strong>{' '}from the sidebar. Unlike the ledger explorer, it is not tied to
					the ledger you are currently exploring: a reconciliation rule names its own ledgers, so it can
					compare accounts <em>within</em> one ledger or <em>across</em> several. It talks to its own
					reconciliation service. A status pill in the top-right shows whether that service is reachable.
					Click it to point the UI at a different recon instance (for example, one wired to a staging
					ledger).
				</P>

				<SubHeading id="v3-rec-process">Observe → detect → resolve</SubHeading>
				<GuideTable
					caption="The reconciliation process"
					columns={['Step', 'What happens', 'Where']}
					rows={[
						[<strong key="observe">Observe</strong>, 'You define rules: the invariants that must hold on your ledgers', <span key="rules-link"><AppLink href="/guide?section=rules">Rules & templates</AppLink></span>],
						[<strong key="detect">Detect</strong>, 'Each evaluation records a PASS, FAIL, or ERROR receipt and, on a failure, may open an alert (a break)', <span key="captures-link"><AppLink href="/guide?section=activity">Rule activity</AppLink></span>],
						[<strong key="resolve">Resolve</strong>, 'A human works each break: acknowledge, resolve, accept, or snooze it', <span key="alerts-link"><AppLink href="/guide?section=alerts">Alerts & resolution</AppLink></span>],
					]}
				/>

				<SubHeading id="v3-rec-tabs">The four tabs</SubHeading>
				<GuideTable
					caption="Reconcile tabs"
					columns={['Tab', 'Purpose']}
					rows={[
						[<strong key="overview">Overview</strong>, 'What needs you now: alerts to handle (open), alerts in progress (acknowledged but still failing), rule health (failing, never evaluated, running on demand only), and the active alerts with their gap'],
						[<strong key="rules">Rules</strong>, <span key="rules-purpose">The checks you define, with an enable toggle and one-click evaluation (see <AppLink href="/guide?section=rules">Rules & templates</AppLink>)</span>],
						[<strong key="alerts">Alerts</strong>, <span key="alerts-purpose">The inbox of breaks to triage and resolve (see <AppLink href="/guide?section=alerts">Alerts & resolution</AppLink>)</span>],
					]}
				/>

				<SubHeading id="v3-rec-first-run">A practical first reconciliation</SubHeading>
				<ol className="list-decimal space-y-1 pl-7 text-sm">
					<li>Open <strong>Rules</strong>, select <strong>New rule</strong>, and choose the template card that describes the control you need.</li>
					<li>Use <strong>Reset example</strong>{' '}to see a complete configuration, then replace the sample ledgers, account selectors, assets, and amounts.</li>
					<li>Choose the <strong>alert grouping period</strong>{' '}and <strong>run mode</strong>. These answer different questions: how failures share an alert, and what triggers an evaluation. A new rule runs every 15 minutes by default; keep a schedule unless the rule is only meant to be run by hand.</li>
					<li>Confirm each account set or source matches exactly what you expect, then select <strong>Test on current balances</strong>: it evaluates the configuration now and shows the verdict and the gap, without saving the rule or opening an alert.</li>
					<li>Turn monitoring <strong>On</strong>{' '}and select <strong>Run now</strong>. The rule row shows the latest result and how far off it is, for example <em>Off by 50.00 USD · tolerance 10.00 USD</em>.</li>
					<li>If it fails, select the result to open the alert, inspect the evidence, and record the operational decision.</li>
				</ol>

				<Callout kind="tip" title="Navigation behaves like the rest of the app">
					Rule names and alert titles open their detail screens. The in-page back arrow returns to the
					list, and the browser Back button also restores the previous Reconcile tab, filter, or detail view.
				</Callout>

				<Callout kind="info" title="Human-first by design">
					Reconcile never silently &quot;fixes&quot; your books. It surfaces a break with its evidence and
					leaves the decision (correct it, accept it, or wait) to a person, keeping an auditable record of
					who did what and why.
				</Callout>
			</Section>
		),
	},
	{
		id: 'rules',
		group: 'Reconciliation',
		label: 'Rules & templates',
		icon: <ListChecks className="size-4" aria-hidden />,
		render: () => (
			<Section
				id="rules"
				eyebrow="Reconciliation"
				title="Rules & templates"
				intro="A rule is an operational control you want to keep true. The Rules tab lists each control with its schedule, its latest result and gap, its live alerts, its monitoring switch and Run now; rules that need attention come first. Select a rule to open its configuration and combined activity timeline."
			>
				<SubHeading id="v3-rec-templates">Templates</SubHeading>
				<GuideTable
					caption="Rule templates"
					columns={['Template', 'Use it to…', 'Typical setup']}
					rows={[
						[<strong key="equation">Balance equation</strong>, 'prove that a signed set of balances nets to zero', 'Two to thirty-two named sources, each with a sign, and a tolerance per asset'],
						[<strong key="consensus">Source consensus</strong>, 'prove independently sourced balances agree', 'Every named source must report, and the widest spread must stay within tolerance'],
						[<strong key="bounds">Balance bounds</strong>, 'detect when one account set leaves an allowed range', 'A minimum reserve, a maximum exposure, or both, per asset'],
						[<strong key="coverage">Coverage-ratio bounds</strong>, 'prove that assets cover liabilities in a given ratio', 'A numerator portfolio (for example cash plus eligible securities) over a denominator (customer funds), with a minimum and a maximum ratio'],
						[<strong key="fx">Exchange-rate bounds</strong>, 'check that two balances in different currencies keep an expected rate', 'A base and a quote source, and a band: a target with a tolerance in basis points, or a minimum and a maximum rate'],
					]}
				/>

				<SubHeading id="v3-rec-create">Creating a rule</SubHeading>
				<P>
					Click <strong>New rule</strong>. The template cards explain the control before you select it, and
					the form then adapts to it: signed named sources for an equation, several sources that must agree
					for a consensus, one account set with limits for bounds.{' '}
					<strong>Reset example</strong>{' '}fills in a complete configuration you can inspect and replace.
					Give the rule an operational name and choose a severity that reflects the response it should
					trigger. Before saving, <strong>Test on current balances</strong>{' '}runs the configuration once
					on today&apos;s balances: the result shows under the form, marked as not saved, and turns stale
					as soon as you edit the configuration again.
				</P>
				<ul className="list-disc space-y-1 pl-5 text-sm">
					<li><strong>Tolerances are per asset, in the asset&apos;s major units</strong> (<em>10.00</em> for <Code>USD/2</Code>), and are stored exactly as integers in minor units. An asset without a tolerance is checked exactly; there is no default. <strong>Balance-bounds limits</strong>{' '}are entered as integers in minor units (cents: <Code>1000</Code> for <Code>USD/2</Code> is 10.00 USD). Everywhere else the UI shows amounts in major units, such as <em>12,000.00 USD</em>; hover a balance to see the exact integer.</li>
					<li><strong>Accounts are chosen by an address selector.</strong>{' '}A trailing <Code>*</Code> matches by prefix (<Code>assets:cash:*</Code>); without it the address matches exactly, so the accounts under <Code>treasury</Code> are <Code>treasury:*</Code>, not <Code>treasury:</Code>. The selector cannot be empty or a bare <Code>*</Code>, which would read every account of the ledger.</li>
					<li><strong>Metadata conditions</strong>{' '}narrow a source further: pick an indexed account-metadata key and an operator suited to its type. Use <em>equals</em> / <em>exists</em> for text and booleans, plus <em>&lt;</em> <em>≤</em> <em>&gt;</em> <em>≥</em> <em>between</em> for numbers and datetimes. Indexed keys are offered live, read through the reconciliation service&apos;s ledger connection.</li>
				</ul>

				<SubHeading id="v3-rec-named-sources">Name your sources instead of ordering them</SubHeading>
				<P>
					Every template reads <strong>named sources</strong>. A source is a name you choose, a ledger, an
					account selector, and the one asset it declares. Configure each by answering three questions:{' '}
					<strong>which ledger</strong>, <strong>which accounts</strong>, and <strong>which value to
					read</strong>. A posting-derived source uses the balance Formance calculates from postings. An
					account-metadata source reads an integer already stored on the account object; it does not
					calculate a balance from postings, and it is aggregate-only.
				</P>
				<P>
					The name is what the rule refers to — an equation&apos;s signs, a rate&apos;s base and quote, a
					ratio&apos;s numerator and denominator all point at names, so reordering the list changes nothing
					and adding a third source is not a different template. Each template evaluates directly in Go:
					there is no generated expression to read.
				</P>
				<GuideTable
					caption="Reading a rule's sources"
					columns={['UI element', 'What it tells you']}
					rows={[
						[<strong key="source-card">Source card</strong>, 'The source name, its ledger, the account selector, and the one asset it contributes'],
						[<strong key="sign">Sign</strong>, 'For an equation, which side of zero this source is added on — give debit-normal sets one sign and credit-normal sets the other, and equal balances on opposite sides cancel'],
						[<strong key="exact">= Exact match</strong>, 'Every configured tolerance is zero; any difference opens a break'],
						[<strong key="tolerated">≈ Within tolerance</strong>, 'At least one non-zero tolerance is allowed; a difference opens a break only outside that band'],
						[<strong key="asset">Asset badge</strong>, 'The single asset this source declares — or every asset the set holds, which fans the rule out to one result per asset'],
						[<strong key="tolerance">Tolerance</strong>, 'The allowed deviation for each asset, shown in major units (10.00 USD)'],
						[<strong key="mapping-warning">Asset mapping warning</strong>, 'A metadata key represents a different asset from the configured tolerance; review the mapping before relying on the rule'],
					]}
				/>
				<P>
					For a metadata source, choose <strong>one metadata key</strong>{' '}and independently state the{' '}
					<strong>one asset</strong>{' '}its integer represents, such as{' '}
					<Code>account.metadata[&quot;value_known.toto&quot;]</Code> → <Code>USD/2</Code>. The key may
					contain the asset name, as in <Code>reported.USD</Code>, but it does not have to. Other assets may
					exist on the selected account; the source reads only the declared one. The account-selection
					metadata filters above remain separate: they choose accounts, while this key supplies the value
					being reconciled.
				</P>

				<SubHeading id="v3-rec-balance-bounds">Configure balance bounds</SubHeading>
				<P>
					Give one account set a minimum, a maximum, or both, per asset, in that asset&apos;s minor units. A
					rule checks the <em>sum</em>{' '}of the set it selects, so a reserve floor across many accounts is
					one rule rather than one per account.
				</P>
				<Callout kind="info" title="The assets you list are the assets checked">
					Bounds are the one place the asset list is <strong>declared</strong>{' '}rather than discovered from
					what the accounts hold, and that is deliberate. A floor has to keep failing when a set drains to
					nothing — if the asset universe came from what the set currently holds, an account emptied to zero
					would leave the universe and its alert would resolve itself at exactly the moment the money left.
					Adding an asset to the bounds table is what starts checking it.
				</Callout>

				<SubHeading id="v3-rec-ratios">Configure coverage and exchange-rate bounds</SubHeading>
				<P>
					Both compare an exact ratio with a band, written as decimals (<Code>1.25</Code>, never a binary
					float). The <strong>gap</strong>{' '}they report is what the alert shows and what an acceptance
					compares:
				</P>
				<ul className="list-disc space-y-1 pl-5 text-sm">
					<li><strong>Coverage ratio:</strong>{' '}how far the numerator is from the bound it crossed, in the asset&apos;s minor units, rounded so that moving the numerator by it is enough. For example <em>Short of coverage by 2,955.00 USD</em>: adding that much cash restores the minimum ratio.</li>
					<li><strong>Exchange rate:</strong>{' '}how far the rate is outside the band, in basis points of the bound it crossed, rounded away from the band. For example <em>Above the band by 68 bps</em>. An acceptance limit for such an alert is typed in basis points.</li>
					<li>A ratio with a zero denominator, or a rate with no base balance, is undefined: the rule fails with no gap, and only an exact acceptance applies.</li>
				</ul>

				<SubHeading id="v3-rec-timing">Choose the alert period and run mode</SubHeading>
				<P>
					These controls are intentionally separate. The <strong>alert grouping period</strong>{' '}defines the
					lifecycle of an alert thread; <strong>run mode</strong>{' '}defines when a new observation is made.
				</P>
				<GuideTable
					caption="Alert grouping and evaluation timing"
					columns={['Setting', 'Practical effect']}
					rows={[
						[<strong key="continuous">Continuous</strong>, 'Matching failed observations keep returning to one ongoing alert thread; there is no period rollover'],
						[<strong key="periodic">Daily / weekly / monthly</strong>, 'Within the active period, matching observations share one alert that can be resolved and reopened. After rollover, the next matching failure creates a new alert'],
						[<strong key="on-demand">On demand</strong>, 'The rule evaluates only when someone selects Run now. The list flags it as “On demand only”: an enabled rule without a schedule looks active but checks nothing by itself'],
						[<strong key="automatic">Automatic schedule</strong>, 'A preset or custom cron expression triggers evaluations in the configured time zone. The default for a new rule is every 15 minutes; the list shows the next run, for example “Runs every 15 minutes (UTC) · next 15:15”'],
					]}
				/>
				<Callout kind="info" title="Period does not mean evaluation frequency">
					A daily alert period does not necessarily mean one evaluation per day. You can evaluate many
					times during that day; matching failures become observations on the same daily alert thread.
				</Callout>

				<SubHeading id="v3-rec-run">Running and toggling</SubHeading>
				<P>
					<strong>Run now</strong>{' '}in the list—or <strong>Evaluate now</strong>{' '}in rule details—runs a rule immediately and reports <em>Pass</em>, <em>Fail</em>, or{' '}
					<em>Error</em>. A pass or fail is recorded as a <AppLink href="/guide?section=activity">capture</AppLink>; a fail
					also opens or updates an <AppLink href="/guide?section=alerts">alert</AppLink>. The <strong>On / Off</strong>{' '}
					switch turns monitoring on or off without deleting the rule. Run now stays in place while the
					switch updates, and is unavailable while the rule is off. Results settle a moment after an
					evaluation, so views refresh themselves briefly rather than assuming an instant update.
				</P>
				<P>
				A failed latest-result badge is a shortcut to the alert raised by that run. Select the rule name
				or the rest of its header to open rule details instead. Under the name, each rule shows its
				schedule and its latest gap; a rule that never ran says <em>Never evaluated</em>. A run
				that updates hundreds of alerts shows <em>Updating alerts…</em>{' '}until it is complete, and
				<em>Last run interrupted</em>{' '}if it was cut short: run the rule again to complete it. The list is
				sorted by <strong>Needs attention</strong>: failing rules first, then those that never ran, then
				passing ones. Delete sits in the <strong>…</strong>{' '}menu of each rule, away from Run now.
				</P>

				<SubHeading id="v3-rec-manage">Editing, duplicating & finding rules</SubHeading>
				<ul className="list-disc space-y-1 pl-5 text-sm">
					<li>Open a rule, then use <strong>Edit</strong>{' '}to change its name, configuration, severity or schedule. The alert period is fixed after creation.</li>
					<li><strong>If someone else changed the rule</strong>{' '}since you opened it, your change is refused rather than written over theirs. The page says so and loads the latest version; apply your change again on top of it.</li>
					<li><strong>Duplicate</strong>{' '}is beside Edit in rule details and starts a new rule prefilled from the existing one.</li>
					<li>Use search, template, severity, monitoring-status, and sort controls to narrow the list. Pagination appears when more than one page of matching rules exists.</li>
				</ul>

				<Callout kind="tip" title="Invalid configuration">
					If a rule&apos;s configuration is rejected (an unsupported operator, or a metadata key that
					isn&apos;t indexed on the ledger), the service names the offending field and the form shows the
					message inline. Fix it and try again.
				</Callout>
			</Section>
		),
	},
	{
		id: 'activity',
		group: 'Reconciliation',
		label: 'Rule activity',
		icon: <History className="size-4" aria-hidden />,
		render: () => (
			<Section
				id="activity"
				eyebrow="Reconciliation"
				title="Rule activity"
				intro="Open a rule to see its current applied configuration followed by one durable activity timeline: configuration changes, evaluation receipts, and the alert lifecycle they caused."
			>
				<SubHeading id="v3-rec-rule-detail">Use rule details as the control record</SubHeading>
				<P>
					Select a rule&apos;s header to open it. The top of the page restates the configured control in the
					same human-readable format used in the Rules list: the named sources, and either{' '}
					<strong>= Exact match</strong>{' '}or <strong>≈ Within tolerance</strong>. Edit, Duplicate, and
					Evaluate live together in the detail header. Sources are shown before the invariant they feed.
				</P>
				<P>
					One <strong>Combined history</strong>{' '}then follows in the exact order recorded by the backend
					journal. Captures are the evaluation receipts within that wider control record; the page does not
					reconstruct history from current alerts or older capture lists.
				</P>

				<SubHeading id="v3-rec-timeline">Reading the timeline</SubHeading>
				<P>
					Activity is listed newest first. Each evaluation shows its result (<em>pass</em>, <em>fail</em>, or
					<em> error</em>) and its gap, whether it was triggered manually or on schedule, its period,
					duration, and the version of the rule it used. A failing evaluation receipt carries the{' '}
					<strong>evidence</strong>{' '}behind the verdict, in major units: for an equation, each source&apos;s
					balance and contribution, how far off it is, and the tolerance; for bounds, the balance and the
					limit it crossed. Start and end times and the control-ledger transaction ID
					are folded under <strong>Technical details</strong>.
				</P>
				<P>
					Alert consequences carrying the same <strong>evaluation id</strong> are grouped with that evaluation
					without changing their journal sequence. Manual alert actions have no evaluation correlation and
					remain standalone entries, making the distinction between automated consequences and operator work clear.
				</P>

				<SubHeading id="v3-rec-captures-vs">Versions and history coverage</SubHeading>
				<P>
					Every change of a rule gives it a new version. Past evaluations stay tied to the version they used,
					and a warning appears when it differs from the current version. A configuration change takes its
					place in the rule&apos;s sequence, between two evaluations: every evaluation after it uses the new
					version. The sequence is the rule&apos;s ordered audit trail. Creation, update, and deletion
					entries can expose their complete snapshots; field differences are shown only when both adjacent
					snapshots have been loaded.
				</P>

				<Callout kind="info" title="The journal is forward-only">
					Activity recorded before the journal was introduced is not inferred from current state. When earlier
					lifecycle events were never recorded, the timeline names the date from which durable activity is available.
					A passing evaluation receipt remains valuable evidence that the control held.
				</Callout>
			</Section>
		),
	},
	{
		id: 'alerts',
		group: 'Reconciliation',
		label: 'Alerts & resolution',
		icon: <Bell className="size-4" aria-hidden />,
		render: () => (
			<Section
				id="alerts"
				eyebrow="Reconciliation"
				title="Alerts & resolution"
				intro="When a rule fails it opens an alert, a break to work. The Alerts tab is the inbox: triage by status and severity, read the evidence, and record how each break was handled."
			>
				<SubHeading id="v3-rec-inbox">The inbox</SubHeading>
				<P>
					The inbox opens on <strong>Active</strong>{' '}alerts: open ones and acknowledged ones, because an
					acknowledged alert is still failing. It can be narrowed to <strong>Open</strong>,{' '}
					<strong>Acknowledged</strong>, <strong>Accepted</strong>, or <strong>Resolved</strong>, or widened to <strong>All</strong>; each
					status filter includes a count. The Overview lists the active alerts, and its{' '}
					<strong>All alerts</strong>{' '}link returns here. The catalogue filters follow the Rules list: search by fingerprint or
					rule name, narrow by rule, severity, or status, then sort by latest, oldest, severity, or occurrence
					count. Selection, grouping, refresh, and bulk actions sit on a separate operations row so they are
					not confused with filters. Each compact card has a header for severity, status, rule, and recurrence,
					followed by a human-readable comparison from the latest observation. Each alert is titled by its
					rule and its gap, for example <em>GL cash matches Stripe balance — Off by 50.00 USD</em>; the
					fingerprint (what failed, such as <Code>asset:USD/2</Code>) and the alert period follow. Select the
					title or open header space to view alert details; select <strong>Open the rule</strong>{' '}to open
					that rule&apos;s <AppLink href="/guide?section=activity">combined activity timeline</AppLink>.
				</P>
				<ul className="list-disc space-y-1 pl-5 text-sm">
					<li><strong>Selection-based triage:</strong>{' '}tick one or more actionable cards and the labelled acknowledge, resolve, accept, and snooze controls appear in the operations row. This is also the bulk workflow.</li>
					<li><strong>Accepted and resolved alerts:</strong>{' '}remain available for inspection but cannot be selected because there is no pending triage action to apply.</li>
					<li><strong>Group by rule:</strong>{' '}creates a collapsible section for each rule on the current page. Its own checkbox selects only that rule&apos;s visible alerts, which is useful when ownership follows the control.</li>
					<li><strong>Auto-refresh:</strong>{' '}polls every ten seconds for new and changed breaks. Leave it off when you need a stable selection for careful bulk work.</li>
				</ul>

				<SubHeading id="v3-rec-meta-alerts">Alerts about the check, not the money</SubHeading>
				<P>
					One entry in the inbox describes the module&apos;s own behaviour rather than a financial break.
					Its fingerprint is <Code>evaluation.failed</Code>, so notifications can route it somewhere
					other than the channel your reconciliation breaks go to.
				</P>
				<GuideTable
					caption="Alerts about the check"
					columns={['Alert', 'What it means', 'What to do']}
					rows={[
						[<strong key="err">evaluation.failed</strong>, 'The run gave no verdict: a ledger did not answer, a query failed, a budget ran out, or the run found more alerts to open at once than the rule allows (200 by default). The alert says why. No other alert of the rule moved.', 'Read the reason. For a failed read, look at the rule’s configuration and the ledger connection. For too many alerts, the evaluation keeps a summary of what it found: this is one systemic failure, not hundreds of separate ones. Fix the cause or narrow the rule. The alert clears itself once a run completes.'],
					]}
				/>
				<Callout kind="info" title="Why none were opened rather than the first few">
					A part of the alerts would look like the whole, and a daily rule checks another day on its next
					run: the rest might never open. Alerts to resolve or to update never fail a run: what does not
					fit in one run waits for the next ones.
				</Callout>

				<SubHeading id="v3-rec-occurrences">Occurrences and evidence</SubHeading>
				<P>
					Within the active alert period, another failure with the same fingerprint returns to the same
					alert. When the gap changed, the alert&apos;s <strong>occurrence count</strong>{' '}increases and its
					evidence is updated. When the gap is the same, the alert does not change at all: neither the
					count nor the <strong>last change</strong>{' '}date moves, and the run is in the rule&apos;s timeline. An
					alert about the check, described above, counts every run.
					The alert may be resolved and later reopened while that period is active. When a daily, weekly,
					or monthly period rolls over, the next matching failure starts a new alert thread. Continuous
					rules have no rollover and keep one ongoing thread.
				</P>

				<SubHeading id="v3-rec-what-drove">What drove the break</SubHeading>
				<P>
					Alert details use one unified <strong>Evaluation history</strong>. The latest evaluation is
					highlighted first with its verdict, trigger, time, evaluation id, and evidence. Earlier captures
					whose evidence includes the same fingerprint are collapsed underneath; expand one to compare how
					the numbers changed. The list covers the last 100 runs of the alert&apos;s period; older runs are in
					the rule&apos;s timeline. The header also links back to the rule and shows first seen, last change, and
					the occurrence count.
				</P>
				<Callout kind="info" title="Captures are evaluation receipts">
					The rule&apos;s <AppLink href="/guide?section=activity">combined activity timeline</AppLink> is the canonical control
					record. Capture evidence remains the receipt for an individual evaluation, while the backend journal
					records configuration and alert lifecycle activity around it.
				</Callout>

				<SubHeading id="v3-rec-actions">Working a break</SubHeading>
				<GuideTable
					caption="Resolution actions"
					columns={['Action', 'Use it when', 'Effect']}
					rows={[
						[<strong key="acknowledge">Acknowledge</strong>, 'You are investigating', 'Marks the break as being worked. It stays active, and counted as in progress, while the rule keeps failing; notifications keep flowing'],
						[<strong key="resolve">Resolve</strong>, 'The break is fixed', 'Closes it. On a continuous rule the rule runs again first, and its history keeps that run: if the gap is still there, the alert stays open and the page says so. A note is optional. Adding the booking transactions records it as fixed by booking: each is checked before the alert closes'],
						[<strong key="accept">Accept</strong>, 'It is a known, tolerated difference', 'Takes it off the active list, with the status Accepted. You choose what stays accepted (see below); a gap outside it reopens the alert. A continuous alert needs an end date (30 days by default, 90 at most); a periodic alert\'s acceptance ends with its period. A note is required'],
						[<strong key="snooze">Snooze / Unsnooze</strong>, 'You are waiting on something (e.g. a bank file)', 'Mutes notifications until a time you set, 90 days ahead at most, then lifts the mute. The alert itself stays active. Closing the alert ends the snooze, so an alert that reopens is never muted by an old one'],
					]}
				/>
				<P>
					You can act from alert details or select one or more alerts in the inbox to reveal the same labelled
					actions. The action form shows how many alerts will be changed. Every action records who acted, from
					the signed-in token (<Code>anonymous</Code>{' '}when the server runs without authentication), and a
					note: required to accept, optional otherwise. Acceptance also
					needs an end date on a continuous alert, and snooze a time within 90 days. Resolve can cite the booking
					transactions that fixed the break, comma-separated: <Code>ledger#id</Code>{' '}for a transaction ID, or{' '}
					<Code>ledger@reference</Code>{' '}for its reference (the ledger needs a reference index for that). Each
					one must exist, not be reverted, sit on one of the rule&apos;s ledgers and be committed after the alert
					first failed; otherwise nothing is written and the page says which one does not match. Alert details show these
					decisions together under <strong>Lifecycle</strong>. If the alert changed after you opened it,
					because someone else acted on it, or a run changed its status or found a different gap, the action is refused rather than
					applied on top: the page says so and loads the latest state, and you apply your action again.
					So you never accept an amount you did not see. A failing run that finds the same gap does not
					count as a change. The other way round also holds: a run that was reading the ledgers while you
					resolved or accepted the alert does not write on top of your action. It reads again, and reopens
					the alert if the gap is still there and is not accepted.
				</P>

				<SubHeading id="v3-rec-accept">What stays accepted</SubHeading>
				<P>
					An accepted alert records the gap you accepted. While later runs keep failing, each one compares its
					gap with what you accepted: inside it, the alert stays accepted; outside it, the alert reopens with
					the reason. Amounts are compared exactly, in the asset&apos;s smallest unit.
				</P>
				<GuideTable
					caption="Acceptance choices"
					columns={['Choice', 'Stays accepted while the gap is', 'Use it when']}
					rows={[
						[<strong key="exact">Exactly this gap</strong>, 'The gap you accepted, to the cent', 'The difference is fixed and documented: any change deserves a look, even a smaller gap'],
						[<strong key="upto">Up to this gap</strong>, 'On the same side, and no larger than the gap you accepted', 'The difference is being cleared in steps, such as funds in transit or a correction booked in parts'],
						[<strong key="limit">Up to a limit</strong>, 'On the same side, and no larger than the amount you set (in basis points for an exchange rate)', 'You expect the gap to grow a little first, for example fees still to come. Only for a single alert; the limit must be at least the current gap'],
						[<strong key="margin">Up to the gap plus a margin</strong>, 'On the same side, and no larger than the gap plus your percentage (100 % at most)', 'You accept many alerts at once and want the same tolerance on each, relative to its own gap'],
					]}
				/>
				<P>
					The form shows the resulting limit before you confirm. A margin becomes an amount when you accept,
					rounded towards the gap, so the limit never exceeds what you asked. Alert details show the
					terms under <strong>Acceptance</strong>: what stays accepted and when it ends. Past its end date an
					acceptance is marked <strong>Expired</strong>, and the next run of the rule decides: it reopens the alert when
					the gap is still there, and closes it when the rule passes. While the rule is off, nothing changes.
					An edit to what the rule checks (its template, sources, terms or limits) also ends the acceptance:
					the next failing run reopens the alert, whatever the gap. A new name, severity, label or schedule does not.
				</P>

				<SubHeading id="v3-rec-closing">How alerts close by themselves</SubHeading>
				<ul className="list-disc space-y-1 pl-5 text-sm">
					<li><strong>The rule passes:</strong>{' '}the alert is resolved automatically, and its history says the rule passed.</li>
					<li><strong>The rule no longer reports it:</strong>{' '}for example after a change to the rule&apos;s sources, a fingerprint can disappear from the result. Its alert is resolved as <em>no longer reported</em>, not as a pass, so nobody reads it as a fixed break.</li>
					<li><strong>The rule is deleted:</strong>{' '}its open and acknowledged alerts are resolved as <em>rule deleted</em>. They stay in the list under <em>Deleted rule</em> with the start of the rule&apos;s ID, with their history.</li>
					<li><strong>The rule is turned off:</strong>{' '}nothing closes. Turning a rule off stops new evidence; it does not settle what was found. Run now is refused until the rule is on again.</li>
				</ul>

				<Callout kind="tip" title="Resolve vs. accept">
					<strong>Resolve</strong>{' '}says &quot;the books were corrected&quot; (ideally with the booking
					reference that fixed them). <strong>Accept</strong>{' '}says &quot;this difference is expected and we
					are choosing to live with it.&quot; Both close the break, but they tell very different stories
					later.
				</Callout>
			</Section>
		),
	},
]
