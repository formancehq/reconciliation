#!/usr/bin/env node
/**
 * Demo seed for the standalone Reconciliation UI.
 *
 * Creates a set of reconciliation rules over the `mortgage` data ledger,
 * evaluates them to produce a mix of passes and failures, and acts on some of
 * the alerts, so every screen has real content: the rules and their timeline,
 * and an alert that is open, acknowledged, resolved and accepted.
 *
 * Talks to the reconciliation HTTP API directly (RECON_API_URL, default :8081).
 * Run it again at any time: it first deletes the rules it created before
 * (matched by the `demo` label).
 *
 * PREREQUISITE: the data ledger must exist and hold the loan:201:* book these
 * rules read. Seed it first with `./scripts/seed-data.sh`.
 *
 * Usage:  ./scripts/seed-data.sh && node scripts/seed-demo.mjs
 *         RECON_API_URL=http://localhost:8081 LEDGER=mortgage node scripts/seed-demo.mjs
 */

const BASE = (process.env.RECON_API_URL || 'http://localhost:8081').replace(/\/+$/, '');
const LEDGER = process.env.LEDGER || 'mortgage';
const ASSET = process.env.ASSET || 'USD/2';
const DEMO_LABEL = 'reconciliation';
const DAY = 24 * 60 * 60 * 1000;

async function api(method, path, body, headers = {}) {
  const res = await fetch(`${BASE}${path}`, {
    method,
    headers: body !== undefined ? { 'Content-Type': 'application/json', ...headers } : headers,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  if (res.status === 204) return undefined;
  const text = await res.text();
  const json = text ? JSON.parse(text) : undefined;
  if (!res.ok) {
    const msg = json?.errorMessage || `HTTP ${res.status}`;
    throw new Error(`${method} ${path} → ${res.status}: ${msg}${json?.details ? ` (${json.details})` : ''}`);
  }
  return json;
}

const A = (address) => ({ $match: { address } });
const ledgerSrc = (id, query) => ({ id, kind: 'ledger', ledger: LEDGER, query, asset: ASSET });

// ── Rule catalogue ──────────────────────────────────────────────────────────
// Each rule is deterministic against the seeded mortgage ledger: the PASS rules
// check invariants that hold, the FAIL rules check ones that don't (so they open
// an alert). `lifecycle` says what to do with that alert; without it, it stays open.
const RULES = [
  {
    key: 'interest-cleared',
    expect: 'PASS',
    body: {
      name: 'Interest accruals cleared to zero',
      templateKind: 'balance_equation',
      templateSpec: {
        sources: [
          ledgerSrc('interest', A('loan:201:interest:*')),
          ledgerSrc('zero', A('loan:201:interest:none')),
        ],
        terms: [
          { source: 'interest', coefficient: 1 },
          { source: 'zero', coefficient: -1 },
        ],
        tolerances: {},
      },
      severity: 'low',
      periodType: 'continuous',
      enabled: true,
    },
  },
  {
    key: 'principal-floor',
    expect: 'PASS',
    body: {
      name: 'Loan 201 principal balance floor',
      templateKind: 'balance_bounds',
      templateSpec: {
        source: ledgerSrc('principal', A('loan:201:principal')),
        bounds: { [ASSET]: { min: '0' } },
      },
      severity: 'info',
      periodType: 'continuous',
      enabled: true,
    },
  },
  {
    key: 'exposure-cap',
    expect: 'FAIL',
    lifecycle: 'ack',
    body: {
      name: 'Loan 201 principal exposure cap',
      templateKind: 'balance_bounds',
      templateSpec: {
        source: ledgerSrc('principal', A('loan:201:principal')),
        bounds: { [ASSET]: { max: '20000000' } },
      },
      severity: 'high',
      periodType: 'continuous',
      enabled: true,
    },
  },
  {
    key: 'company-vs-investor',
    expect: 'FAIL',
    lifecycle: 'resolve',
    // The two sub-ledgers differ by 190,000.00: allow it, then resolve.
    fix: {
      templateSpec: {
        sources: [
          ledgerSrc('company', A('loan:201:company:*')),
          ledgerSrc('investor', A('loan:201:investor:*')),
        ],
        terms: [
          { source: 'company', coefficient: 1 },
          { source: 'investor', coefficient: -1 },
        ],
        tolerances: { [ASSET]: '19000000' },
      },
    },
    body: {
      name: 'Company vs investor sub-ledger parity — loan 201',
      templateKind: 'balance_equation',
      templateSpec: {
        sources: [
          ledgerSrc('company', A('loan:201:company:*')),
          ledgerSrc('investor', A('loan:201:investor:*')),
        ],
        terms: [
          { source: 'company', coefficient: 1 },
          { source: 'investor', coefficient: -1 },
        ],
        tolerances: {},
      },
      severity: 'medium',
      periodType: 'continuous',
      enabled: true,
    },
  },
  {
    key: 'repaid-vs-principal',
    expect: 'FAIL',
    lifecycle: 'accept',
    body: {
      name: 'Repaid ledger reconciles to principal — loan 201',
      templateKind: 'balance_equation',
      templateSpec: {
        sources: [
          ledgerSrc('repaid', A('loan:201:repaid:*')),
          ledgerSrc('principal', A('loan:201:principal')),
        ],
        terms: [
          { source: 'repaid', coefficient: 1 },
          { source: 'principal', coefficient: -1 },
        ],
        tolerances: { [ASSET]: '100' },
      },
      severity: 'medium',
      periodType: 'continuous',
      enabled: true,
    },
  },
  {
    key: 'company-floor',
    expect: 'FAIL',
    body: {
      name: 'Loan 201 company allocation floor',
      templateKind: 'balance_bounds',
      templateSpec: {
        source: ledgerSrc('company', A('loan:201:company:*')),
        bounds: { [ASSET]: { min: '5000000' } },
      },
      severity: 'high',
      periodType: 'continuous',
      enabled: true,
    },
  },
];

async function listRules() {
  const r = await api('GET', '/rules');
  return r?.cursor?.data ?? [];
}

async function cleanup() {
  const mine = (await listRules()).filter((r) => r?.labels?.demo === DEMO_LABEL);
  for (const r of mine) {
    await api('DELETE', `/rules/${encodeURIComponent(r.id)}`).catch(() => {});
  }
  if (mine.length) console.log(`· cleared ${mine.length} previously-seeded rule(s)`);
}

async function main() {
  console.log(`Seeding reconciliation demo → ${BASE} (ledger "${LEDGER}", asset "${ASSET}")`);

  // Health check first — fail fast with a helpful message.
  try {
    await api('GET', '/_healthcheck');
  } catch {
    console.error(`\n✗ Recon backend not reachable at ${BASE}.`);
    console.error(`  Start it:  go run . serve --ledger-grpc-address 127.0.0.1:8888 --ledger-insecure --listen :8081\n`);
    process.exit(1);
  }

  await cleanup();

  // 1) Create the rules, labelled so that the next run finds them.
  const created = [];
  for (const rule of RULES) {
    const body = { ...rule.body, labels: { ...(rule.body.labels || {}), demo: DEMO_LABEL, loan: '201' } };
    const r = await api('POST', '/rules', body);
    created.push({ ...rule, id: r.data.id });
    console.log(`+ rule "${rule.body.name}" [${rule.body.templateKind}] → ${r.data.id}`);
  }

  // 2) Evaluate each rule twice to build a short history.
  for (const round of [1, 2]) {
    for (const rule of created) {
      const { data } = await api('POST', `/rules/${encodeURIComponent(rule.id)}/evaluate`);
      const verdict = data.verdict.toUpperCase();
      if (round === 1) {
        const expected = verdict === rule.expect ? '' : `  (expected ${rule.expect})`;
        console.log(`  ▸ evaluate "${rule.body.name}" → ${verdict}${expected}`);
      }
    }
  }

  // 3) Act on the alerts.
  for (const rule of created) {
    if (!rule.lifecycle) continue;
    const alerts = await api('GET', `/alerts?ruleID=${encodeURIComponent(rule.id)}`);
    const alert = alerts.cursor.data[0];
    if (!alert) {
      console.log(`  ! no alert found for "${rule.body.name}" (skipping ${rule.lifecycle})`);
      continue;
    }
    if (rule.lifecycle === 'ack') {
      await api('POST', `/alerts/${alert.id}/ack`, { note: 'Investigating the exposure breach.' });
      console.log(`  ✓ acknowledged "${rule.body.name}"`);
    } else if (rule.lifecycle === 'resolve') {
      // The rule runs again before the alert closes: fix what it checks first.
      const { data: current } = await api('GET', `/rules/${encodeURIComponent(rule.id)}`);
      await api('PATCH', `/rules/${encodeURIComponent(rule.id)}`, rule.fix, { 'If-Match': `"${current.version}"` });
      await api('POST', `/alerts/${alert.id}/resolve`, { note: 'The agreed gap was missing from the rule.' });
      console.log(`  ✓ resolved "${rule.body.name}"`);
    } else if (rule.lifecycle === 'accept') {
      await api('POST', `/alerts/${alert.id}/accept`, {
        note: 'Known timing difference between repayment posting and principal roll-forward.',
        expiresAt: new Date(Date.now() + 30 * DAY).toISOString(),
      });
      console.log(`  ✓ accepted "${rule.body.name}"`);
    }
  }

  console.log('\n✓ Demo seed complete. Open the UI at http://localhost:3003');
}

main().catch((e) => {
  console.error('\n✗ Seed failed:', e.message);
  process.exit(1);
});
