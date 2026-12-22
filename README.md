# datafuel-go

Go client for the [DataFuel](https://datafuel.ai) scraping API. No dependencies outside the standard library. Go 1.23+.

```bash
go get github.com/Datafuel-ai/datafuel-go
```

```go
client := datafuel.New(os.Getenv("DATAFUEL_API_KEY"))

markdown, err := client.Markdown(ctx, "https://example.com")
```

## Authentication

Get a scraping key (`df_key_…`) from your [DataFuel dashboard](https://dashboard.datafuel.ai) and set it as `DATAFUEL_API_KEY`:

```bash
export DATAFUEL_API_KEY=df_key_...
```

`datafuel.New("")` reads the variable; `datafuel.New("df_key_...")` takes the key directly. With neither, every call returns `datafuel.ErrNoAPIKey` before anything is sent. The key goes out in the `X-API-Key` header. Keep it server-side: never ship it in browser or app code. Rotate it with `client.ResetAPIKey(ctx)`.

## Pick the call

| You have | Call | Blocks? |
|---|---|---|
| One URL | `Scrape` / `Markdown` | yes |
| A site, need its URL list | `Map` | yes |
| A start URL, need many pages | `Crawl`, or `StartCrawl` + `WaitCrawl` + `CrawlPages` | `Crawl` does |
| A list of known URLs | `RunJob`, or `CreateJob` + `WaitJob` + `JobResults` | `RunJob` does |
| A Google search | `Search`, or `CreateSearchJob` for a batch of queries | `Search` does |
| A question for an AI engine | `Ask`, or `CreateAskJob` for a batch of prompts | `Ask` does |
| A task ID from a job or crawl | `GetTask` / `WaitTask` | `WaitTask` does |
| Earlier jobs, tasks, usage | `ListJobs` / `ListTasks` / `Analytics` / `Transactions` | yes |
| What a request may contain | `JSInstructions` / `AIProviders` / `ProxyLocations` / `ProxyASNs` / `Capabilities` | yes |
| The anti-bot wall in front of a URL | `CheckProtection` | yes |
| Be told when a job or crawl ends | `Webhook` on the request, or `CreateWebhookEndpoint` | no |

Start with plain `Scrape`. Turn on `JSRendering` only when the page comes back empty: it is slower and costs five times the credits on a Basic proxy. `Map` a section before you `Crawl` it, it costs one credit and tells you how big it is.

## Scrape

`Scrape` calls the [Unlocker API](https://datafuel.ai/scraping/unlocker) for one URL:

```go
res, err := client.Scrape(ctx, &datafuel.ScrapeRequest{
    URL:   "https://shop.example.com/p/42",
    Proxy: datafuel.Proxy{Type: datafuel.ProxyPremium, Country: "US"},
    ScrapeOptions: datafuel.ScrapeOptions{
        JSRendering:     true,
        WaitForSelector: "#price",
        Extract:         map[string]string{"title": "h1", "price": "#price"},
    },
})
if errors.Is(err, datafuel.ErrBlocked) {
    // 403/429/503 or an anti-bot wall. Refunded. res.Protection names the vendor.
}

var fields map[string][]string
err = res.Decode(&fields)
```

`Result` carries the metadata next to the content. Read it first:

| Field | Meaning |
|---|---|
| `StatusCode` | What the target answered. A 404 still completes and bills. |
| `FinalURL`, `Redirected` | Where the page really came from. |
| `Blocked`, `Protection` | The target refused the request. The task failed and was refunded. |
| `CreditsUsed` | Charged for this task, 0 when it failed. |
| `URL`, `Query`, `Prompt` | The task's input. Job entries carry it also when failed or pending, so each one can be matched to its target. |

`res.Text()` returns html or markdown, `res.Decode(&v)` structured output, `res.Image()` screenshot bytes.

With `JSRendering`, `JSInstructions` runs browser actions before the capture. Pass a slice of single-action maps: they run in the order you list them and an action can repeat. `BlockResources` skips resource types you do not need (`BlockResource` takes a single one).

```go
ScrapeOptions: datafuel.ScrapeOptions{
    JSRendering: true,
    JSInstructions: []map[string]any{
        {"fill": []string{"input[name=q]", "laptops"}},
        {"click": "button[type=submit]"},
        {"wait_ms": 1000},
    },
    BlockResources: []string{"Image", "Font", "Media"},
},
```

The older form, one map keyed by action, still works, but its order is not guaranteed and an action cannot repeat. `client.JSInstructions(ctx)` lists the actions.

`AI: &datafuel.AIOptions{Prompt: ..., Provider: "openai", APIKey: ...}` post-processes the page with an LLM ([LLM-ready extraction](https://datafuel.ai/use-cases/llm-ready-extraction)). `Provider` is required, `Model` is optional and must be one of those `client.AIProviders(ctx)` lists. Crawls reject `AI`.

## Crawl

The [Crawl API](https://datafuel.ai/scraping/crawl) follows links from a start URL and scrapes the pages it finds:

```go
id, err := client.StartCrawl(ctx, &datafuel.CrawlRequest{
    URL:           "https://example.com/docs",
    MaxPages:      200,
    ExcludePaths:  []string{`\.pdf$`},
    ScrapeOptions: datafuel.ScrapeOptions{Format: datafuel.FormatMarkdown},
})
status, err := client.WaitCrawl(ctx, id) // status.StopReason: max_pages, max_depth_exhausted, ...

for page, err := range client.CrawlPages(ctx, id) {
    if err != nil { return err }
    if page.Err() != nil { continue } // failed or blocked (refunded), expired, or unavailable
    fmt.Println(page.URL, page.Depth, len(page.Text()))
}
```

`client.Crawl(ctx, req)` does all three in one call:

```go
crawl, err := client.Crawl(ctx, req)
fmt.Println(crawl.StopReason, crawl.TotalCost, len(crawl.Pages))
```

Check `StopReason`: `insufficient_credits` means the crawl ended early. If the context ends first, `crawl.ID` is still set. The crawl keeps running and billing server side, so pick it up with `WaitCrawl` and `CrawlPages`. `RunJob` does the same with `results.ID`.

Unset limits use the API defaults: 100 pages, depth 3, 5 pages in flight.

`client.CancelCrawl(ctx, id)` stops a running crawl, `client.CancelJob(ctx, id)` a job. Pending pages and tasks are refunded (`RefundedTasks`, `RefundedCredits`); those already in flight finish and bill. A finished one returns `ErrJobNotCancellable`.

## Jobs

```go
results, err := client.RunJob(ctx, &datafuel.JobRequest{
    URLs:          urls,
    ScrapeOptions: datafuel.ScrapeOptions{Format: datafuel.FormatMarkdown},
})
for _, task := range results.Tasks {
    if err := task.Err(); err != nil { /* this URL failed or has no result body, the others did not */ }
}
```

`Err()` is also set for a task that completed but whose entry carries no body: `ErrResultExpired` once the body is past its 30-day retention (`task.Expired()`), and `ErrResultUnavailable` when this results page could not load it, after a storage error or timeout (`task.Unavailable()`). An unavailable entry keeps its metadata and its body is still stored: fetch the results page again to get it. Crawl pages work the same way.

A job takes 1 to 10,000 URLs: too many fail with `ErrJobTooManyTargets`, an empty list with `ErrMissingTarget`.

`RunJob` and `JobResults` return every task, fetching as many result pages as it takes. For a large job, read it a page at a time with `JobResultsPage(ctx, id, cursor, limit)` (default 50, max 100) and pass `NextCursor` back until it is empty.

## Search

`Search` calls the [Search API](https://datafuel.ai/scraping/serp): Google results as structured JSON.

```go
res, err := client.Search(ctx, &datafuel.SearchRequest{Query: "best crm", Country: "us", Language: "en"})
var serp datafuel.SearchResult
err = res.Decode(&serp)
for _, row := range serp.Organic { fmt.Println(row.Position, row.Title, row.URL) }
```

Results are JSON unless you set `Format` to `FormatHTML` or `FormatMarkdown`. `SearchResult` types the main fields: the page counts, `Organic` and `AIOverview`. Embed it in your own struct to read the other sections, such as `places` or `knowledge_graph`. `Location`, `UULE` and `Lat`/`Lon` are mutually exclusive. Searches leave through DataFuel's own pool: pick the market with `Country` and `Language`; `ProxyCountry` is accepted but not used yet.

- `Page` is how many result pages to fetch (default 1, capped at 10). They come back merged into one `Organic` list with running positions, each row's `Page` saying where it was found; the other sections come from page 1. A search costs 10 credits per page. Pages Google did not serve come back in `MissingPages`, with the reason in `MissingReason`, and are refunded: pages 4 and later can be `sign_in_required` when Google answers them with its sign-in wall. The result's `Page` is the number of the last page returned.
- `Start` is the result offset of the first page, a multiple of 10 up to 90: `Start: 10, Page: 1` returns page 2 only. Pages from separate requests can repeat or miss results; for one consistent list use `Page` alone.
- `ResolveURL: true` resolves Google's `/goto` links to their targets (a few seconds more). Without it most results carry only `redirect`.
- `Engine: datafuel.SearchEngineShopping` with `URL` (a `/search` product link with `ibp=oshop` and `prds`, e.g. from `product_grids`) reads one Google Shopping product page: offers, rating, reviews, specifications, variants. On a job, pass `URLs` instead of `Queries`; setting `URL` returns `ErrSearchJobURL` before any request.
- `Engine: datafuel.SearchEngineMaps` searches Google Maps: up to 20 places a page, `Start: 20` for the next ones. Centre it with `Location` or `Lat`/`Lon` (otherwise it centres on the capital of `Country`) and filter with `Zoom`, `MinRating`, `OpenState`, `OpenOnDay` + `OpenAtHour` and `MinPrice` / `MaxPrice`. `DataID`, `PlaceID` or `LudoCID` without a `Query` returns that one place. Hotels in a search carry a nightly `Price` (`Value`, `Currency`, `Raw`), nil for other places. `SearchEngineMapsReviews` and `SearchEngineMapsPhotos` take one of those ids and return reviews (`SortBy`, `TopicID`, `Num`, or a `Query` to search inside them) or photos (`CategoryID`); pass the result's `NextPageToken` back for the next page. Decode into `MapsResult`, `MapsReviews` or `MapsPhotos`. Each Maps request costs 10 credits, fields an engine does not use are ignored, `Page` and `Device` included, and a place with no reviews or photos is refunded. A `SearchEngineMaps` job runs one search per query; reviews and photos have no job form.
- `Device: datafuel.DeviceMobile` or `DeviceTablet` returns the results Google shows there (default `DeviceDesktop`), with `OS: datafuel.OSIOS` for an iPhone or iPad (default `OSAndroid`). Phones, Android tablets and iPads with `ResolveURL` get no `total_results`.
- `AIOverview: true` adds Google's AI overview, when it shows one, as `SearchResult.AIOverview` (text, products, references):

```go
res, err := client.Search(ctx, &datafuel.SearchRequest{Query: "best crm", Page: 5, AIOverview: true})
var serp struct {
    datafuel.SearchResult
    Places []struct{ Title, Address string } `json:"places"`
}
err = res.Decode(&serp)
fmt.Println(serp.AIOverview != nil, len(serp.Organic), len(serp.Places))
fmt.Println(serp.MissingPages, serp.MissingReason) // refunded, e.g. [4 5] sign_in_required
```

```go
res, err := client.Search(ctx, &datafuel.SearchRequest{Query: "coffee", Engine: datafuel.SearchEngineMaps, Location: "Austin, Texas"})
var maps datafuel.MapsResult
err = res.Decode(&maps)

res, err = client.Search(ctx, &datafuel.SearchRequest{Engine: datafuel.SearchEngineMapsReviews, DataID: maps.Places[0].DataID, SortBy: "newest"})
var reviews datafuel.MapsReviews
err = res.Decode(&reviews) // reviews.NextPageToken pages on
```

## Ask

`Ask` calls the [LLM Scraper API](https://datafuel.ai/scraping/llm-scraper): what ChatGPT, Gemini, Perplexity and the other engines answer to a prompt.

```go
res, err := client.Ask(ctx, &datafuel.AskRequest{
    Prompt: "best crm for startups",
    Engine: datafuel.EngineDuckAI,
    Model:  "claude-haiku-4-5",
})
var answer struct {
    Text      string `json:"text"`
    Citations []any  `json:"citations"`
}
err = res.Decode(&answer)
```

`Model` only works with `EngineDuckAI`; the accepted models are listed on `AskRequest.Model`, anything else is rejected with `ErrInvalidAttributes`. On `EngineDuckAI`, `WebSearch` only affects the `tinfoil/*` models; other duck_ai models ignore it. `FollowUp` works on `EngineOpenAI` and `EnginePerplexity` only; on other engines the task fails and is refunded. `res.Engine` names the engine the task asked for. `Format` is ignored: answers are always JSON.

## Webhooks

Set `Webhook` on a job or crawl to get one signed `POST` when it finishes, with counts but no results:

```go
id, err := client.CreateJob(ctx, &datafuel.JobRequest{
    URLs:    urls,
    Webhook: &datafuel.Webhook{URL: "https://example.com/hooks/datafuel", Metadata: map[string]string{"run": "42"}},
})
secret, err := client.WebhookSecret(ctx) // verify deliveries with any Standard Webhooks library
```

`Scrape` takes no webhook. To get one page this way, send it as a one-URL job: `URLs: []string{url}`.

To receive every job or crawl event, create an account endpoint. Store its own secret: only creating the endpoint and `RotateWebhookEndpointSecret` return one:

```go
ep, err := client.CreateWebhookEndpoint(ctx, &datafuel.CreateWebhookEndpointRequest{
    URL:        "https://example.com/hooks/datafuel",
    EventTypes: []string{"crawl.*", "job.failed"},
})
_, err = client.TestWebhookEndpoint(ctx, ep.ID)
page, err := client.ListWebhookDeliveries(ctx, &datafuel.WebhookDeliveriesOptions{EndpointID: ep.ID, Status: "failed"})
```

`GetWebhookEndpoint`, `ListWebhookEndpoints`, `UpdateWebhookEndpoint`, `DeleteWebhookEndpoint`, `RotateWebhookSecret`, `RotateWebhookEndpointSecret` and `RetryWebhookDelivery` cover the rest. These writes are not retried automatically.

## Map

The [Map API](https://datafuel.ai/scraping/map) lists the URLs of a site without scraping them:

```go
site, err := client.Map(ctx, &datafuel.MapRequest{URL: "https://example.com", Search: "blog", Limit: 500})
for _, link := range site.Links { fmt.Println(link.URL) }
```

An empty `site.Links` comes with a `site.Reason`. `no_links_on_page` usually means the navigation is rendered client-side.

## Usage and history

```go
usage, err := client.Analytics(ctx, &datafuel.AnalyticsOptions{Interval: "weekly"})
fmt.Println(usage.Summary.SuccessRate, usage.Summary.AvgCreditsPerRequest)

page, err := client.ListJobs(ctx, &datafuel.ListOptions{Type: "crawl", Limit: 20})
failed, err := client.ListTasks(ctx, &datafuel.ListTasksOptions{
	ListOptions: datafuel.ListOptions{Status: datafuel.StatusFailed},
	JobID:       page.Jobs[0].ID,
})
history, err := client.Transactions(ctx, &datafuel.TransactionsOptions{Operation: "refund", Limit: 50})
```

`ListJobs` and `ListTasks` run newest first; pass `NextCursor` back as `Cursor` until it is empty. Task items carry no result: call `GetTask` for it. `Start` and `End` are sent as UTC days and `End` is inclusive. `Transactions` pages with `Page` and `Limit`, and its `Sums` total each operation over the whole range. In `Analytics`, `StatusCode` 0 means the target never answered (timeout, DNS).

```go
credits, err := client.Balance(ctx)
split, err := client.BalanceSplit(ctx)
fmt.Println(split.Plan, split.Payg)
```

`Balance` is what you can spend. It is made of plan credits and pay-as-you-go credits. Plan credits are spent first; unused ones roll over when the plan renews and expire if it is not renewed. Pay-as-you-go credits come from one-time credit packs (a `purchase` transaction), are spent after plan credits and never expire. Each transaction's `PlanAmount` is the part of `Amount` that moved plan credits. Plans, packs and the credit cost of each call: [pricing](https://datafuel.ai/pricing).

## Account and config

```go
caps, err := client.Capabilities(ctx)                         // which task types and LLM engines are on
actions, err := client.JSInstructions(ctx)                    // browser actions JSInstructions accepts
providers, err := client.AIProviders(ctx)                     // providers and models AIOptions accepts
countries, err := client.ProxyLocations(ctx, datafuel.ProxyPremium) // countries, regions, cities
asns, err := client.ProxyASNs(ctx, "US", datafuel.ProxyPremium)
checks, err := client.CheckProtection(ctx, []string{"https://shop.example.com/"}) // anti-bot vendor per URL, nothing scraped
health, err := client.Health(ctx, true)                       // health.OK() is false while a dependency is down
```

## Errors

All work with `errors.Is` and `errors.As`.

- `datafuel.ErrNoAPIKey`: no key was passed and `DATAFUEL_API_KEY` is empty. Returned before any request.
- `*datafuel.APIError`: the API refused the request. Sentinels: `ErrUnauthorized`, `ErrForbidden` (the account is deactivated), `ErrInsufficientCredits`, `ErrRateLimited`, `ErrNotFound`, `ErrInvalidAttributes`, `ErrMissingTarget` (no URL, query or prompt, or an empty job), `ErrIdempotencyKeyReused`, `ErrTaskAlreadyExists` and `ErrJobAlreadyExists` (the create collided with an existing row without being a replay; nothing was charged, send it again), `ErrJobTooManyTargets`, `ErrJobNotCancellable`, `ErrInvalidQueryParam`, `ErrResultExpired` (the result is past its 30-day retention; `Err()` and `Decode` return it for expired job and crawl entries, and `Result.Expired()` reports them).
- Webhook and cursor refusals are `*datafuel.APIError` too: `ErrInvalidWebhookURL`, `ErrInvalidWebhookMetadata`, `ErrInvalidWebhookEndpoint`, `ErrWebhookEndpointNotFound` and `ErrWebhookDeliveryNotFound` (both also match `ErrNotFound`), `ErrWebhookEndpointLimitReached`, `ErrWebhookEndpointExists`, `ErrWebhookTestInProgress`, `ErrWebhookDeliveryNotRetryable`, `ErrWebhooksUnavailable`, `ErrInvalidCursor`.
- `ErrTaskStillProcessing`: the API answered 202, the task has not finished. `Scrape`, `Map`, `Search` and `Ask` handle it by re-sending with the same `Idempotency-Key` until the task is done, so you only see it, together with the context error, when your context ends first. Send the request again with the same `IdempotencyKey` to pick the task up.
- `ErrModuleUnavailable`, `ErrEngineUnavailable`: an operator switched a task type or LLM engine off, e.g. during a provider outage. The reason is in the error message, nothing is charged, and the SDK does not retry. `client.Capabilities(ctx)` lists what is on.
- `ErrServiceUnavailable`: `503 SERVICE_UNAVAILABLE`, the API could not reach a backing store. It is transient, so the SDK retries it like any other 503, unlike `ErrModuleUnavailable` and `ErrEngineUnavailable`.
- `*datafuel.TaskError`: the API accepted the task but the page could not be scraped. Matches `ErrTaskFailed`, and `ErrBlocked` when the target refused. The `Result` is returned together with the error. Failed tasks are refunded.
- `datafuel.ErrResultUnavailable`: not an `*APIError`, the API sends no error code for it. `Err()` and `Decode` return it for a job or crawl entry whose stored body that results page could not load, and `Result.Unavailable()` reports it. The body is still stored: fetch the results page again.

## Retries and idempotency

Every write carries an `Idempotency-Key`, generated unless you set `IdempotencyKey` on the request. That makes retries safe: network errors and 429/502/503/504 answers are retried with backoff, reusing the key, so a retry attaches to the task already running instead of charging twice. Other 4xx errors are never retried.

A key replays its stored result, failures included. To run a failed scrape again, send a new request rather than the same key.

## Options

```go
datafuel.New(key,
    datafuel.WithBaseURL("https://scraping-api.staging.datafuel.ai/api/v1"),
    datafuel.WithMaxRetries(4),
    datafuel.WithPollInterval(5*time.Second),
    datafuel.WithHTTPClient(myClient),
    datafuel.WithUserAgent("my-app/1.2"),
)
```

Do not put a short `Timeout` on the HTTP client: `Scrape` blocks until the page is ready. Bound calls with the context.

## Try it

```bash
DATAFUEL_API_KEY=df_key_... go run ./examples/quickstart https://example.com
```

## Links

- [DataFuel](https://datafuel.ai): scraping APIs and proxy networks
- [Documentation](https://docs.datafuel.ai): guides and the full API reference
- [Pricing](https://datafuel.ai/pricing)
- [Dashboard](https://dashboard.datafuel.ai): API keys, usage and credits
- [Changelog](https://datafuel.ai/changelog)
- [Use cases](https://datafuel.ai/use-cases), e.g. [AI training data and RAG](https://datafuel.ai/use-cases/ai-training-data-rag) and [SERP scraping](https://datafuel.ai/use-cases/serp-scraping)
- [Blog](https://datafuel.ai/blog), e.g. [website to Markdown for LLMs](https://datafuel.ai/blog/website-to-markdown-for-llms)

## License

MIT, see [LICENSE](LICENSE).
