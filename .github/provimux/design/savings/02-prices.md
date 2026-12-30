# Prices: where they come from, which row gets which, and the formulas

For the worker who builds the backend. A price is five numbers in US dollars per million tokens: input, output, cache read, cache write, 1 hour cache write; the last three may be missing.

**Changed on 2026-12-01 (the owner's rule "clients read providers.dev as is").** Prices come from providers.dev, by the entry each row's answers named. OpenRouter's list, the rewriting of model ids into OpenRouter ids and Provimux's own table are gone, and so are the stand-in prices of the formula (section 6). This document is as built after that change; the design of 2026-11-20 is in git history.

## 1. One source: the entry's own price

Provimux holds providers.dev's entry summaries as received (`../prices-and-cache.md` 4.0 and 6.2). A row is priced by the summary of **its entry**: the providers.dev entry the answers it counts named (`X-Provimux-Entry`, `../answered-by.md` 4), read from what the gateway sent, never from the model's name.

| From the summary | Read as | Reading rule |
|---|---|---|
| `price_at_publication.rates`, `meter` `text.input`, `text.output`, `text.cache_read`, a rate keyed by no lifetime, in USD per 1,000,000 tokens | input, output, cache read | row 6 |
| the same, `meter` `text.cache_write` | a write of a lifetime the usage reports (1 hour, 30 minutes, 12 hours): the rate keyed by that many seconds (3,600, 1,800, 43,200), else the rate keyed by no lifetime; a write of no reported lifetime (and 5 minutes): the rate keyed by no lifetime, else the rate of the shortest lifetime | row 7, R5 |
| `price_at_publication.next_change` | its `rates` from its `at` on | R4 |
| `pricing.introductory` | before its `list_from` (a date, from 00:00 UTC): input `price_in`, output `price_out`, and no cache read or cache write (it states none), in place of the rates above | R4 |
| `pricing.billing` | `not_applicable`: no price. `reference` (a subscription counted at the API list price of `price_from`) and `per_use`: the entry's own rates | row 10 |

A rate in another currency or unit, a size tier and a service tier are not read: a day's total has no request sizes and no tiers (section 7).

## 2. When the entry is known

The usage record of an answer carries its attempt's context. Savings reads the entry there by the same rules as the answer's statement (`coreauth.ProvimuxEntryOfAttempt`, set by `sdk/cliproxy` at start): the gateway as shipped, no plugin for the credential, one request of the attempt that could have produced the answer, and a row of the map for what it sent. Where any is missing the row has no entry and is unpriced. The row key carries the entry (`e`, `schemas/day.schema.json`), so one model answered as two entries is two rows.

## 3. Without providers.dev

| Situation | Prices in use | The answer |
|---|---|---|
| summaries held | the held dataset, fetched every 6 hours | `prices.providers_dev.dataset_version` and `generated_at` |
| providers.dev unreachable since the last fetch | the held dataset, however old | the same, with its date |
| `models.published-lists: false`, Home mode, or nothing ever fetched | none | `dataset_version` null; every row that has no recorded price is unpriced |

Unpriced is not lost: requests and tokens are recorded all the same, and a row that got no price is valued as soon as its entry's summary is held (section 5).

## 4. From a row to a price

Input: the row's entry. Output: the entry's price, its source (`providers.dev`), its id (the entry) and its match (`entry`); or nothing.

| Row | Price |
|---|---|
| `e` names an entry whose summary is held, with an input and an output rate | that price |
| `e` names an entry with no summary held, with `billing: not_applicable`, or without an input or output rate | none: unpriced |
| no `e` (the answer named no entry), or a folded row | none: unpriced |

An unpriced model says why in the answer (`models[].unpriced_reasons`, one value per reason among its rows): `no_entry` (no `e`), `no_price` (an entry whose summary is held publishes no price for the tokens used: no input or output rate, or none for a bucket the row holds, section 6), `prices_not_held` (an entry, and no providers.dev dataset held).

A model served by a subscription is valued at the API list price providers.dev publishes for its entry (`billing: reference`, `price_from`): the question the page answers is what these tokens would have cost on an API key. Where providers.dev publishes none, the row is unpriced; no price of another entry stands in.

## 5. A day keeps the prices it was valued with

Only tokens are stored, so the dollars are computed when the page asks. If they were computed with today's list, last March's total would move whenever a price changes, and the owner's "saved $X in March" would not be a number that stays.

So each day's value carries a `prices` map and each row a `pm` (the price id: its entry) and `pmm` (the match). **A row's price is decided once, when its first answer is recorded** (`HandleUsage`), from the summary held then: the price of its entry in effect at the instant it was answered (R4). The deltas keep it beside the row, and a save or a read only uses it: when the deltas make a new row of the day, the row gets `pm` and `pmm` and the day's prices get that price unless they already have one for that entry and period; a row the day already has keeps what it has, priced or not. Nothing is ever priced again from a later summary: not at a save, not at a read. A row whose first answer got no price stays unpriced: `prices_not_held` where no summary was held for its entry then, `no_price` where the entry had no price.

**A request is priced by the instant it was answered, in UTC** (`RequestedAt` plus its latency, else when its usage record came), never by the local day it is counted under or by when the day is saved. Its **price period** is a field of its row (`pp`), beside its entry and never part of it, and is one of three:

- none: the entry's schedule was held when it was answered and no change of its price came before that instant (an entry whose price states no change is always here); priced just before the entry's first change, or at the prices held where it states none;
- the instant, in RFC 3339 UTC, of the latest change at or before it (R4: an introductory price's `list_from`, `next_change.at`); priced at that instant;
- `unknown`: no schedule was held for the entry when it was answered. Such a row is never priced, whatever a later summary says: it is unpriced for good (`prices_not_held`). A later summary cannot say which side of a change the answer fell on: providers.dev drops a `next_change` once it has passed. **The cost:** only requests answered in the minutes before the gateway first holds providers.dev's summaries after a start: until the disk copy is read at the start of the first round, or, with no copy (a first start, or the copy ignored), until the first fetch is accepted.

A day keeps one price per entry and period: `prices` by entry for rows with no period, as before, and `period_prices` (entry and period, each its own field) for the others. A row's `pm` is its entry. An entry id is never cut or joined with a period: an id holding `@` (`google-vertex/claude-fable-5-2@default`) is the same in the stored row, its price and the answer, whose `price.period` gives the period apart. `TestSavingsPricesEachRequestAtItsInstantAcrossAChange` (1M uncached input of Gemini 3.8 Flash at 23:59Z on 31 December and 1M at 00:01Z on 1 January, one local day in Bucharest: $0.75 + $1.50), `TestSavingsPricesARequestSavedAfterAChangeAtItsOwnInstant` (answered before, saved after: $0.75), `TestSavingsPricesEachRequestAtItsInstantAcrossANextChange`, `TestSavingsADayWithoutAChangeIsUnchanged`, `TestSavingsARequestAnsweredBeforeItsScheduleWasHeldStaysUnpriced` (answered at 00:01Z on 1 January with no summary held: unpriced, never $0.75), `TestSavingsAnEntryWithoutAChangeIsNotPricedLate`, `TestSavingsAnUnknownScheduleStaysUnknownThroughRefreshes` (answered after a change with no summary held; unpriced through a summary that states the change and a refreshed one that has dropped it), `TestSavingsAnEntryIDWithAnAtSignStaysAsItIs`, `TestSavingsARefreshBeforeTheSaveChangesNoPrice` (answered at 23:59Z on 31 December at $0.75; a refreshed summary without the elapsed change is held before the save and the read: still $0.75), `TestSavingsAChangePublishedAfterTheAnswerChangesNoPrice`.

When a range is read:

| Row | Valued with | Counted as |
|---|---|---|
| has `pm` (stored, or decided in the deltas) | the day's price of its entry and period | priced; `models[].price.basis` `recorded` |
| has no `pm` | nothing | `estimate.unpriced_requests`, `unpriced_tokens`; `models[].price` null |

So a summary that arrives later values nothing recorded before it, and a refreshed summary that has dropped an elapsed change, or a change published after the answer, moves no price. `estimate.floating_requests` is always 0 and `basis` always `recorded`: they stay for clients that read them. Reads never write. A price a day recorded before 2026-12-01 (`src` `openrouter` or `provimux`) is no longer used: its row has no entry, so it is unpriced.

## 6. Formulas

Per row of a day, with the counters `U` = `in`, `R` = `cr`, `W` = `cw`, `W5` = `cw5`, `W1` = `cw1h`, `W30` = `cw30m`, `W12` = `cw12h`, `O` = `out`, and the price `pi` input, `po` output, `pr` cache read, `pw` cache write (no lifetime reported), `pw5`, `pw1`, `pw30`, `pw12` the write of 5 minutes, 1 hour, 30 minutes and 12 hours, in dollars per million tokens:

```
cost               = ( U*pi + R*pr + (W - W5 - W1 - W30 - W12)*pw + W5*pw5 + W1*pw1 + W30*pw30 + W12*pw12 + O*po ) / 1,000,000
cost_without_cache = ( (U + R + W)*pi + O*po ) / 1,000,000
saved_by_caching   = cost_without_cache - cost
```

- **Saved by caching is net of the cache-write premium.** Writing a cache costs more than plain input (1.25 times for 5 minutes, 2 times for 1 hour at Anthropic's list prices [ran, in the list]); that premium is subtracted. A row that wrote and never read has a negative saving, and the page shows it as it is.
- `O` includes reasoning tokens; they are billed as output. `unc` tokens are in no amount.
- **A write is priced at the lifetime the usage reports.** One million 12-hour write tokens on `openai/gpt-6.2-sol` (30 minutes at $2.50, 12 hours at $5.00) cost $5.00 (`TestACacheWriteIsPricedAtItsReportedLifetime`). A lifetime's rate is the entry's rate keyed by that lifetime (300, 3,600, 1,800 or 43,200 seconds), else its rate keyed by no lifetime (the price of every lifetime).
- **Only a write of no reported lifetime takes the default write price** `pw` (the rate keyed by no lifetime, else the shortest lifetime's, R5). A write reported at 5 minutes is priced at `pw5` alone: one million 5-minute write tokens on an entry that publishes only a 1-hour write rate leave the row unpriced (`TestAFiveMinuteWriteNeedsItsOwnRate`).
- **No rate stands in for another.** A bucket that holds tokens (`R`, `W - W5 - W1 - W30 - W12`, `W5`, `W1`, `W30`, `W12`) needs the entry's rate for it; where the entry publishes none, the row is unpriced (in `estimate.unpriced_requests`), never valued at the input price or another lifetime's.
- Amounts are computed per row and day in `float64`, summed over the range, and rounded to 6 decimals when written to the response. No estimate is ever stored.

Over any set of rows (the totals, a breakdown row):

```
cache_hit_rate = sum(R) / sum(U + R + W)        null when the denominator is 0; 4 decimals
reported_cost  = ( sum(cost) + sum(ucost) ) / 1,000,000,000   dollars
```

Worked example, the first row of the second day in `examples/days.json` (`claude-subscription/claude-opus-5-5` at its reference price 4 / 20 / 0.2 / 5 / 8): `U` 710,000, `R` 138,400,000, `W` = `W1` 6,100,000, `O` 3,300,000.
cost = 2.84 + 27.68 + 0 + 48.80 + 66.00 = **145.32**; without the cache = 580.84 + 66.00 = **646.84**; saved = **501.52**; hit rate = 138.4 / 145.21 = **0.9531**. [ran]

### The page's numbers, in the owner's order

| # | The owner asked for | Field |
|---|---|---|
| 1 | worth of prompt caching (the headline; not money saved, it includes subscription requests at list price) | `totals.estimate.saved_by_caching_usd` |
| 2 | subscription against API key | `group=kind`: `requests` of the `oauth` and the `apikey` row |
| 3 | estimated cost of subscription requests at API list price | the `oauth` row's `estimate.cost_usd` |
| 4 | real API-key cost through OpenRouter | the `apikey` row's `reported_cost.usd`, with `reported_cost_hosts` |
| 5 | cache hit rate | `totals.cache_hit_rate` |
| 6 | per client key | `group=key` |

Two of them need a sentence on the page, because the number alone would claim too much (`04-console-page.md`):

- **1** covers all requests at list price. On an API key that is money; on a subscription caching saves quota, not dollars. The `group=kind` rows give both parts.
- **3** is what the subscription requests would have cost on an API key. It is not what the subscription saved: Provimux does not know what the subscription costs.

## 7. What the estimate does not know

| Not modelled | Effect |
|---|---|
| Prices that rise above a prompt size (an entry's `price_at_publication.tiers`) | a daily total has no request sizes; long prompts are valued at the lower price, so cost and saving are understated. The answer says so: `prices.rates` is `base`, and the page says "at base list prices" |
| Fast mode and priority tiers (the record has `ResponseServiceTier`, `Detail.Speed`; `usage_helpers.go:2842-2848`) | valued at the standard price: understated |
| Web search, image, audio and per-request fees | not valued |
| Discounts, credits, a negotiated price | list price is used |
| Which account kind is tried first | recorded as it happened. Subscription before API key is a priority the owner sets, not a default; the page reports counts and does not say Provimux chose |

Where a real charge exists (`reported_cost` on OpenRouter rows), the page can put the estimate of the same rows beside it; that is the reader's check on the estimate.
