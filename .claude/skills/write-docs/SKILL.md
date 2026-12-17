---
name: write-docs
description: Write and maintain this repository's internal docs to the Ledger's standard. Use when adding, updating or reviewing a page under docs/, when a code change alters documented behavior, when a doc has drifted from the code, or when deciding which page owns a fact.
---

# Write docs

The standard is the Ledger's: `docs/technical/contributing/documentation.md` in `formancehq/ledger`, applied to this repository. Its core idea is the **contract**: a page states what the code guarantees now, once, in the page that owns it.

For the sentences themselves, call the Skill tool with `formance-skills:formance-technical-writing`. If it is missing, run `/formance-setup`; until then, write short sentences in the present tense, active voice, US spelling. Where the two disagree, this file and the style of the page you edit win.

## 1. Find the owner

To review an existing page with no code change behind it, take every statement of the page as the scope and go to step 2.

1. List each behavior the change adds, alters or removes. An internal refactor that keeps every contract needs no doc edit: say so and stop.
2. Match each behavior to its owning page, with the "Owns" column of `docs/technical/README.md`. The "Docs" table of `AGENTS.md` adds the owners outside that index: `openapi.yaml`, the release handover, the ADR index.
3. Search `docs/` for other copies of the fact. Each copy becomes a link to the owner.

Add a page only when no owner fits. It then gets a row in `docs/technical/README.md`, under its kind.

Done when every behavior has one owner and every other copy is listed.

## 2. Know the kind of page

The section of `docs/technical/README.md` that lists a page sets its rules.

| Kind | States | Dates, commits, ticket keys |
|---|---|---|
| Current behavior | The contract as the code has it now | None, except the revision that pins an external fact |
| Release record | What was proven or decided, and when | Required: each fact carries its date or commit |
| Design not implemented | A proposal, opened by a line that says no code does this | Allowed |
| ADR (`docs/prd/`) | One decision, its reasons, the alternatives | Allowed. Its status and implementation live in `docs/prd/adr-index.md` |

Content of another kind moves to a page of that kind, behind a link.

## 3. Check the facts

Read the evidence before writing the sentence: the code, a test, `openapi.yaml`, or the `--help` output. Copy names, limits and defaults from there. When a page and the code disagree, the code decides what the page says. If the code looks like the bug, report it to the user and leave that statement alone until they decide.

A fact about another repository is checked there:

- Ledger: on a fetched `origin/main`, cited in the page with its SHA and `path:line`.
- go-libs and other Go modules: at the version `go.mod` pins.
- Operator, Webhooks: on a fetched `origin/main`. Name the SHA in your report.

A fact you could not check stays as it is, and your report says so.

Done when you can name the file or the test behind every claim in scope: the ones you add, the rest of the sections you edit, or the whole page in a review.

## 4. Write the contract

- **Present tense, current state.** Describe what happens, as if it had always been so. The story of the change goes to the commit message, the ADR or a release record.
- **The reason next to the rule.** Give the failure the rule prevents, as a condition: "If occurrences counted, a busy period would stay capped for good."
- **Limits as facts.** Say what the service does not do and what the reader gets instead. Roadmap and ticket keys stay in the release records and in Jira. A link to an RFC or an ADR is welcome when it gives the reason for a rule.
- **Real names.** Write the symbol, the flag, the route or the test as the code spells it, and one term per concept across pages.
- **Anonymous cases.** Describe a customer, prospect or partner by their role and need: "a design partner", "a platform that holds customer funds". In examples, name ledgers, rules and sources by function (`main`, `psp`, `treasury`). This holds for every kind of page, for `openapi.yaml`, and for test fixtures: the repository and its history outlive the relationship. A vendor the product integrates with, such as a PSP, keeps its name.
- **Failure order as it runs.** For durability and recovery, give the order of the writes and what remains after a failure at each point.
- **Goal first in an index.** An index page routes with an "I want to..." table. The facts stay in the pages it links to.

Before and after:

> Until 2026-12-09 the budget did not exist, so the Ledger refused a busy period's batch (EN-1234). Fixed now ✅.

> Without the byte budget, the Ledger would refuse a busy period's batch (`METADATA_LIMIT_EXCEEDED`) on every run, and nothing would move in the period.

## 5. Verify

1. Run the checker from the repository root:

   ```bash
   python3 .claude/skills/write-docs/scripts/check_docs.py
   ```

   It fails on a broken local link or anchor, and on a date, a ticket key or a status emoji in a current-behavior page. Its `review` lines point at words that often carry history: read each one in context, and rewrite it if it tells a story. It knows a few words only, so look for history yourself too ("stored before this check").
2. If you renamed or removed a heading, search the code and the frontend for the old name. The checker reads Markdown only.
3. Read every proper noun and every example value in the diff (ledger names, rule names, quotes). Each one is a product, a vendor, a technology or a function. If you cannot tell whether a name is a customer's, ask the user. The checker cannot do this: a list of names to reject would itself publish them.
4. Read the diff once as a new engineer. Every fact you removed is either false, or present in its owner.
5. Follow "Definition of done" in `AGENTS.md`. For a Markdown-only change, its test and lint items have nothing to check: report them as not run.

Done when the checker passes and the report to the user names the drift you corrected, the pages you changed, and any check you did not run.
