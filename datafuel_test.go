package datafuel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

// fakeAPI serves handler and returns a client pointed at it.
func fakeAPI(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return New("df_key_test", WithBaseURL(srv.URL), WithPollInterval(time.Millisecond), WithMaxRetries(2))
}

func readBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("request body is not JSON: %v: %s", err, raw)
	}
	return body
}

func TestScrapeSendsEnvelopeAndDecodesResult(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/task" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-Key") != "df_key_test" {
			t.Errorf("missing api key header")
		}
		if r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("writes must carry an Idempotency-Key")
		}
		body := readBody(t, r)
		if body["type"] != "unlocker" || body["proxy_type"] != "Premium" || body["proxy_country"] != "US" {
			t.Errorf("envelope = %v", body)
		}
		attrs := body["attributes"].(map[string]any)
		if attrs["url"] != "https://example.com" || attrs["result_format"] != "markdown" || attrs["js_rendering"] != true {
			t.Errorf("attributes = %v", attrs)
		}
		if attrs["include_images"] != false {
			t.Errorf("include_images=false must be sent, got %v", attrs["include_images"])
		}
		if attrs["extract_selector"] != `{"title":"h1"}` {
			t.Errorf("extract_selector must be a JSON object string, got %#v", attrs["extract_selector"])
		}
		if attrs["result_use_ai"] != true || attrs["result_ai_prompt"] != "list prices" {
			t.Errorf("AI options not flattened: %v", attrs)
		}
		if _, ok := attrs["wait_for_selector"]; ok {
			t.Errorf("zero options must be omitted: %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","status_code":200,"final_url":"https://example.com/",
			"redirected":true,"credits_used":20,"result":{"data":"# Hello"}}`)
	})

	noImages := false
	res, err := client.Scrape(context.Background(), &ScrapeRequest{
		URL:   "https://example.com",
		Proxy: Proxy{Type: ProxyPremium, Country: "US"},
		ScrapeOptions: ScrapeOptions{
			Format: FormatMarkdown, JSRendering: true, IncludeImages: &noImages,
			Extract: map[string]string{"title": "h1"},
			AI:      &AIOptions{Prompt: "list prices"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "# Hello" || !res.Redirected || res.CreditsUsed != 20 || res.Pending() {
		t.Fatalf("result = %+v", res)
	}
}

func TestScrapeBlockedReturnsResultAndTaskError(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"t1","status":"failed","status_code":403,"blocked":true,"protection":"cloudflare",
			"credits_used":0,"error":"blocked by cloudflare (status 403)",
			"result":{"status":"failed","error_detail":"blocked by cloudflare (status 403)","status_code":403}}`)
	})
	res, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "https://example.com"})
	if !errors.Is(err, ErrBlocked) || !errors.Is(err, ErrTaskFailed) {
		t.Fatalf("err = %v", err)
	}
	var taskErr *TaskError
	if !errors.As(err, &taskErr) || taskErr.Result.Protection != "cloudflare" {
		t.Fatalf("TaskError missing envelope: %v", err)
	}
	if res == nil || res.StatusCode != 403 || res.CreditsUsed != 0 {
		t.Fatalf("result must come back with the error: %+v", res)
	}
}

func TestAPIErrorsMatchSentinels(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
		io.WriteString(w, `{"code":"INSUFFICIENT_CREDITS","message":"Not enough credits to run this task"}`)
	})
	_, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "https://example.com"})
	if !errors.Is(err, ErrInsufficientCredits) || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 402 {
		t.Fatalf("APIError = %+v", apiErr)
	}
}

func TestRetriesReuseTheIdempotencyKey(t *testing.T) {
	var calls atomic.Int32
	var keys []string
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"id":"t1","status":"completed","credits_used":1,"result":{"data":"ok"}}`)
	})
	res, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "https://example.com"})
	if err != nil || res.Text() != "ok" {
		t.Fatalf("res=%v err=%v", res, err)
	}
	if len(keys) != 3 || keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("retries must reuse one key: %v", keys)
	}
}

func TestClientErrorsAreNotRetried(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"code":"INVALID_ATTRIBUTES","message":"bad"}`)
	})
	_, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "x"})
	if !errors.Is(err, ErrInvalidAttributes) || calls.Load() != 1 {
		t.Fatalf("err=%v calls=%d", err, calls.Load())
	}
}

func TestMapDecodesLinks(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/map" {
			t.Errorf("path = %s", r.URL.Path)
		}
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["url"] != "https://example.com" || attrs["search"] != "blog" || attrs["limit"] != float64(50) {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"m1","status":"completed","credits_used":1,"result":{"data":{
			"url":"https://example.com","total":1,"credits":1,"sitemaps":["https://example.com/sitemap.xml"],
			"links":[{"url":"https://example.com/blog/a","source":"sitemap","lastmod":"2026-01-01"}]}}}`)
	})
	site, err := client.Map(context.Background(), &MapRequest{URL: "https://example.com", Search: "blog", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if site.Total != 1 || site.Links[0].Source != "sitemap" || site.Task.ID != "m1" {
		t.Fatalf("site = %+v", site)
	}
}

func TestRunJobPollsUntilDone(t *testing.T) {
	var polls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/job":
			body := readBody(t, r)
			if body["multithreaded"] != true {
				t.Errorf("jobs run concurrently by default: %v", body)
			}
			if urls := body["attributes"].(map[string]any)["urls"].([]any); len(urls) != 2 {
				t.Errorf("urls = %v", urls)
			}
			io.WriteString(w, `{"id":"j1"}`)
		case r.URL.Path == "/job/j1":
			status := "processing"
			if polls.Add(1) >= 3 {
				status = "completed"
			}
			io.WriteString(w, `{"status":"`+status+`","tasks_count":2}`)
		case r.URL.Path == "/job/j1/results":
			io.WriteString(w, `{"tasks_count":2,"tasks_failed":1,"tasks_complete":1,"tasks_result":[
				{"id":"a","status":"completed","credits_used":1,"result":{"data":"<html>"}},
				{"id":"b","status":"failed","credits_used":0,"error":"request timed out","result":{"status":"failed"}}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	results, err := client.RunJob(context.Background(), &JobRequest{URLs: []string{"https://a.io", "https://b.io"}})
	if err != nil {
		t.Fatal(err)
	}
	if polls.Load() != 3 || len(results.Tasks) != 2 {
		t.Fatalf("polls=%d tasks=%d", polls.Load(), len(results.Tasks))
	}
	if results.Tasks[0].Err() != nil || !errors.Is(results.Tasks[1].Err(), ErrTaskFailed) {
		t.Fatalf("per-task errors wrong: %v / %v", results.Tasks[0].Err(), results.Tasks[1].Err())
	}
}

func TestCrawlFollowsCursors(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/crawl":
			attrs := readBody(t, r)["attributes"].(map[string]any)
			if attrs["max_pages"] != float64(3) || attrs["result_format"] != "markdown" {
				t.Errorf("attributes = %v", attrs)
			}
			if _, ok := attrs["max_depth"]; ok {
				t.Errorf("unset limits must be left to the API defaults: %v", attrs)
			}
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"job_id":"c1"}`)
		case r.URL.Path == "/crawl/c1":
			io.WriteString(w, `{"status":"completed","stop_reason":"max_pages","pages":{"done":3},"total_cost":3}`)
		case r.URL.Path == "/crawl/c1/results" && r.URL.Query().Get("cursor") == "":
			io.WriteString(w, `{"pages":[
				{"url":"https://a.io/","depth":0,"task_id":"p0","status":"completed","credits_used":1,"result":{"data":"root"}},
				{"url":"https://a.io/x","depth":1,"task_id":"p1","status":"completed","credits_used":1,"result":{"data":"x"}}],
				"next_cursor":"n1"}`)
		case r.URL.Path == "/crawl/c1/results" && r.URL.Query().Get("cursor") == "n1":
			io.WriteString(w, `{"pages":[{"url":"https://a.io/y","depth":1,"task_id":"p2","status":"failed","blocked":true,
				"credits_used":0,"result":{"status":"failed"}}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.String())
		}
	})
	crawl, err := client.Crawl(context.Background(), &CrawlRequest{
		URL: "https://a.io", MaxPages: 3, ScrapeOptions: ScrapeOptions{Format: FormatMarkdown},
	})
	if err != nil {
		t.Fatal(err)
	}
	if crawl.ID != "c1" || crawl.StopReason != "max_pages" || crawl.TotalCost != 3 {
		t.Fatalf("crawl status lost: %+v", crawl.CrawlStatus)
	}
	pages := crawl.Pages
	if len(pages) != 3 || pages[1].Text() != "x" || pages[1].Depth != 1 || pages[1].TaskID != "p1" {
		t.Fatalf("pages = %+v", pages)
	}
	if !errors.Is(pages[2].Err(), ErrBlocked) {
		t.Fatalf("blocked page must report ErrBlocked, got %v", pages[2].Err())
	}
}

func TestWaitStopsWithContext(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"processing"}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	status, err := client.WaitCrawl(ctx, "c1")
	if !errors.Is(err, context.DeadlineExceeded) || status == nil || status.Status != StatusProcessing {
		t.Fatalf("status=%v err=%v", status, err)
	}
}

func TestResultHelpers(t *testing.T) {
	structured := &Result{Payload: Payload{Data: json.RawMessage(`{"title":["Hi"]}`)}}
	var fields map[string][]string
	if err := structured.Decode(&fields); err != nil || fields["title"][0] != "Hi" {
		t.Fatalf("Decode: %v %v", fields, err)
	}
	if structured.Text() != `{"title":["Hi"]}` {
		t.Fatalf("Text on structured data = %q", structured.Text())
	}
	shot := &Result{Payload: Payload{Data: json.RawMessage(`"aGk="`)}}
	if img, err := shot.Image(); err != nil || string(img) != "hi" {
		t.Fatalf("Image: %q %v", img, err)
	}
	stub := &Result{Payload: Payload{Status: StatusProcessing}}
	if !stub.Pending() || stub.Err() != nil {
		t.Fatalf("running stub must be pending without error")
	}
	if err := stub.Decode(&fields); err == nil {
		t.Fatal("Decode without data must fail")
	}
}

func TestBalance(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/@me/balance" {
			t.Errorf("path = %s", r.URL.Path)
		}
		io.WriteString(w, `{"balance":4200}`)
	})
	if got, err := client.Balance(context.Background()); err != nil || got != 4200 {
		t.Fatalf("balance=%d err=%v", got, err)
	}
}

func TestBalanceSplit(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/@me/balance" {
			t.Errorf("path = %s", r.URL.Path)
		}
		io.WriteString(w, `{"balance":4200,"plan_balance":3200,"payg_balance":1000}`)
	})
	got, err := client.BalanceSplit(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if *got != (BalanceSplit{Balance: 4200, Plan: 3200, Payg: 1000}) {
		t.Fatalf("split = %+v", *got)
	}
}

func TestMeReadsTheCreditPools(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/@me" {
			t.Errorf("path = %s", r.URL.Path)
		}
		io.WriteString(w, `{"email":"a@b.test","credit_balance":4200,"plan_credit_balance":3200,"payg_credit_balance":1000}`)
	})
	me, err := client.Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if me.CreditBalance != 4200 || me.PlanCreditBalance != 3200 || me.PaygCreditBalance != 1000 {
		t.Fatalf("profile = %+v", *me)
	}
}

func TestCancelledIsTerminal(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"cancelled","stop_reason":"cancelled"}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	status, err := client.WaitCrawl(ctx, "c1")
	if err != nil || status.Status != StatusCancelled {
		t.Fatalf("a cancelled crawl must end the wait: status=%v err=%v", status, err)
	}
}

func TestStickySessionTravelsInAttributes(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		attrs := body["attributes"].(map[string]any)
		if attrs["proxy_session_id"] != "s1" || attrs["proxy_ttl"] != float64(300) {
			t.Errorf("%s: session must be in attributes, got %v", r.URL.Path, attrs)
		}
		if _, ok := body["proxy_session_id"]; ok {
			t.Errorf("%s: the API ignores an envelope-level session id", r.URL.Path)
		}
		if body["proxy_country"] != "DE" {
			t.Errorf("%s: country belongs in the envelope: %v", r.URL.Path, body)
		}
		switch r.URL.Path {
		case "/job":
			io.WriteString(w, `{"id":"j1"}`)
		case "/crawl":
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"job_id":"c1"}`)
		default:
			io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{"url":"https://a.io","links":[]}}}`)
		}
	})
	proxy := Proxy{Country: "DE", SessionID: "s1", TTL: 300}
	if _, err := client.CreateJob(context.Background(), &JobRequest{URLs: []string{"https://a.io", "https://b.io"}, Proxy: proxy}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.StartCrawl(context.Background(), &CrawlRequest{URL: "https://a.io", Proxy: proxy}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "https://a.io", Proxy: proxy}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Map(context.Background(), &MapRequest{URL: "https://a.io", Proxy: proxy}); err != nil {
		t.Fatal(err)
	}
}

func TestGetTaskStillProcessing(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"code":"TASK_STILL_PROCESSING","message":"Task is still processing"}`)
	})
	res, err := client.GetTask(context.Background(), "t9")
	if err != nil || !res.Pending() || res.ID != "t9" || res.Status != StatusProcessing {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestAskSendsPromptAndEngine(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		attrs := body["attributes"].(map[string]any)
		if body["type"] != "llm_scraping" || attrs["prompt"] != "best crm" || attrs["engine"] != "perplexity" || attrs["websearch"] != true {
			t.Errorf("body = %v", body)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","credits_used":100,"result":{"data":"HubSpot"}}`)
	})
	res, err := client.Ask(context.Background(), &AskRequest{Prompt: "best crm", Engine: EnginePerplexity, WebSearch: true})
	if err != nil || res.Text() != "HubSpot" {
		t.Fatalf("res=%v err=%v", res, err)
	}
}

func TestNoAPIKeyFailsBeforeAnyRequest(t *testing.T) {
	t.Setenv("DATAFUEL_API_KEY", "")
	client := New("", WithBaseURL("http://127.0.0.1:1"), WithHTTPClient(nil))
	if _, err := client.Balance(context.Background()); !errors.Is(err, ErrNoAPIKey) {
		t.Fatalf("err = %v", err)
	}
}

func TestRunJobKeepsIDWhenContextEnds(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{"id":"j7"}`)
			return
		}
		io.WriteString(w, `{"status":"processing"}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	results, err := client.RunJob(ctx, &JobRequest{URLs: []string{"https://a.io", "https://b.io"}})
	if !errors.Is(err, context.DeadlineExceeded) || results == nil || results.ID != "j7" {
		t.Fatalf("a timed-out job must still report its id: results=%+v err=%v", results, err)
	}
}

func TestBackoffNeverOverflows(t *testing.T) {
	for _, attempt := range []int{0, 4, 35, 63, 1000} {
		if d := backoff(attempt, 0); d <= 0 || d > 8*time.Second {
			t.Fatalf("backoff(%d) = %v", attempt, d)
		}
	}
	if d := backoff(0, 90*time.Second); d != 30*time.Second {
		t.Fatalf("Retry-After must be capped at 30s, got %v", d)
	}
}

func TestNilRequestsReturnAnError(t *testing.T) {
	client := New("df_key_test")
	ctx := context.Background()
	if _, err := client.Scrape(ctx, nil); !errors.Is(err, ErrNilRequest) {
		t.Fatalf("Scrape: %v", err)
	}
	if _, err := client.Map(ctx, nil); !errors.Is(err, ErrNilRequest) {
		t.Fatalf("Map: %v", err)
	}
	if _, err := client.Crawl(ctx, nil); !errors.Is(err, ErrNilRequest) {
		t.Fatalf("Crawl: %v", err)
	}
	if _, err := client.RunJob(ctx, nil); !errors.Is(err, ErrNilRequest) {
		t.Fatalf("RunJob: %v", err)
	}
	if _, err := client.Ask(ctx, nil); !errors.Is(err, ErrNilRequest) {
		t.Fatalf("Ask: %v", err)
	}
}

func TestSwitchedOffEngineIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"code":"ENGINE_UNAVAILABLE","message":"This engine is switched off at the moment: temporarily unavailable"}`)
	})
	_, err := client.Ask(context.Background(), &AskRequest{Prompt: "hi", Engine: EngineGoogleAIMode})
	if !errors.Is(err, ErrEngineUnavailable) || errors.Is(err, ErrModuleUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("a deliberate switch-off must not be retried, got %d calls", calls.Load())
	}
}

func TestCapabilities(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/config/capabilities" {
			t.Errorf("path = %s", r.URL.Path)
		}
		io.WriteString(w, `{"modules":[{"name":"crawl","enabled":true}],
			"engines":[{"name":"openai","enabled":true},{"name":"google_ai_mode","enabled":false,"reason":"temporarily unavailable"}]}`)
	})
	caps, err := client.Capabilities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !caps.EngineEnabled(EngineOpenAI) || caps.EngineEnabled(EngineGoogleAIMode) || caps.EngineEnabled("clippy") {
		t.Fatalf("caps = %+v", caps)
	}
	if caps.Engines[1].Reason != "temporarily unavailable" {
		t.Fatalf("reason lost: %+v", caps.Engines[1])
	}
}

func TestScrapeStillProcessingReplaysWithSameKey(t *testing.T) {
	var calls atomic.Int32
	var keys []string
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"code":"TASK_STILL_PROCESSING","message":"The task is still being processed. Please try again."}`)
			return
		}
		io.WriteString(w, `{"id":"t1","status":"completed","credits_used":1,"result":{"data":"done"}}`)
	})
	res, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "https://example.com"})
	if err != nil || res.Text() != "done" || res.ID != "t1" {
		t.Fatalf("a 202 must be polled, not returned as a result: res=%+v err=%v", res, err)
	}
	if len(keys) != 3 || keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("replays must reuse one key: %v", keys)
	}
}

func TestStillProcessingSurfacesWhenContextEnds(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		io.WriteString(w, `{"code":"TASK_STILL_PROCESSING","message":"The task is still being processed. Please try again."}`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	site, err := client.Map(ctx, &MapRequest{URL: "https://example.com"})
	if site != nil || !errors.Is(err, ErrTaskStillProcessing) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("site=%+v err=%v", site, err)
	}
	if _, err := client.Markdown(ctx, "https://example.com"); err == nil {
		t.Fatal("Markdown must not return empty text for an unfinished task")
	}
}

func TestWaitTaskPollsUntilDone(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/task/t9" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"code":"TASK_STILL_PROCESSING","message":"still processing"}`)
			return
		}
		io.WriteString(w, `{"id":"t9","status":"completed","credits_used":1,"result":{"data":"ok"}}`)
	})
	res, err := client.WaitTask(context.Background(), "t9")
	if err != nil || res.Text() != "ok" || calls.Load() != 3 {
		t.Fatalf("res=%+v err=%v calls=%d", res, err, calls.Load())
	}
}

func TestSearchSendsSERPAttributes(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/task" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("writes must carry an Idempotency-Key")
		}
		body := readBody(t, r)
		attrs := body["attributes"].(map[string]any)
		if body["type"] != "serp" || attrs["query"] != "best crm" || attrs["country"] != "us" ||
			attrs["page"] != float64(2) || attrs["lat"] != 52.5 || attrs["nfpr"] != true || attrs["ai_overview"] != true || attrs["device"] != "mobile" || attrs["result_format"] != "markdown" {
			t.Errorf("body = %v", body)
		}
		if _, ok := body["proxy_type"]; ok {
			t.Errorf("serp takes no proxy type: %v", body)
		}
		if _, ok := attrs["location"]; ok {
			t.Errorf("zero fields must be omitted: %v", attrs)
		}
		io.WriteString(w, `{"id":"s1","status":"completed","credits_used":50,"result":{"data":{"organic":[{"title":"HubSpot"}]}}}`)
	})
	lat, lon, nfpr := 52.5, 13.4, true
	res, err := client.Search(context.Background(), &SearchRequest{
		Query: "best crm", Country: "us", Page: 2, Lat: &lat, Lon: &lon, NFPR: &nfpr, AIOverview: true, Device: DeviceMobile, Format: FormatMarkdown,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Organic []struct{ Title string } `json:"organic"`
	}
	if err := res.Decode(&out); err != nil || out.Organic[0].Title != "HubSpot" {
		t.Fatalf("decode: %+v %v", out, err)
	}
}

func TestSearchAndSearchJobSendDeviceTabletAndOS(t *testing.T) {
	var paths []string
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["device"] != "tablet" || attrs["os"] != "ios" {
			t.Errorf("%s attributes = %v", r.URL.Path, attrs)
		}
		io.WriteString(w, `{"id":"s1","status":"completed"}`)
	})
	ctx := context.Background()
	search := SearchRequest{Device: DeviceTablet, OS: OSIOS}
	if _, err := client.CreateSearchJob(ctx, &SearchJobRequest{Queries: []string{"a"}, SearchRequest: search}); err != nil {
		t.Fatal(err)
	}
	search.Query = "a"
	if _, err := client.Search(ctx, &search); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "/job" || paths[1] != "/task" {
		t.Fatalf("paths = %v", paths)
	}
}

func TestCreateSearchJobSendsQueries(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		body := readBody(t, r)
		attrs := body["attributes"].(map[string]any)
		if r.URL.Path != "/job" || body["type"] != "serp" || body["multithreaded"] != false || attrs["language"] != "de" {
			t.Errorf("%s body = %v", r.URL.Path, body)
		}
		if qs := attrs["queries"].([]any); len(qs) != 2 {
			t.Errorf("queries = %v", qs)
		}
		if _, ok := attrs["query"]; ok {
			t.Errorf("a job must not send query: %v", attrs)
		}
		io.WriteString(w, `{"id":"j2"}`)
	})
	id, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{
		Queries: []string{"a", "b"}, Sequential: true,
		SearchRequest: SearchRequest{Query: "ignored", Language: "de"},
	})
	if err != nil || id != "j2" {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestAskSendsLocation(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["location"] != "Berlin, Germany" {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","credits_used":100,"result":{"data":"ok"}}`)
	})
	if _, err := client.Ask(context.Background(), &AskRequest{Prompt: "p", Engine: EngineOpenAI, Location: "Berlin, Germany"}); err != nil {
		t.Fatal(err)
	}
}

func TestMapSendsUserAgent(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["user_agent_type"] != "firefox" || attrs["user_agent"] != "bot/1" {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"m1","status":"completed","credits_used":1,"result":{"data":{"url":"https://a.io","links":[]}}}`)
	})
	if _, err := client.Map(context.Background(), &MapRequest{URL: "https://a.io", UserAgentType: "firefox", UserAgent: "bot/1"}); err != nil {
		t.Fatal(err)
	}
}

func TestCancelJobAndCrawl(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/job/j1/cancel":
			io.WriteString(w, `{"status":"cancelled","tasks_count":5,"tasks_done":2,"tasks_remaining":0,"total_cost":5,
				"refunded_tasks":3,"refunded_credits":3}`)
		case r.Method == http.MethodPost && r.URL.Path == "/crawl/c1/cancel":
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"code":"JOB_NOT_CANCELLABLE","message":"The job already finished and cannot be cancelled"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	res, err := client.CancelJob(context.Background(), "j1")
	if err != nil || res.Status != StatusCancelled || res.RefundedTasks != 3 || res.RefundedCredits != 3 || res.TasksCount != 5 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, err := client.CancelCrawl(context.Background(), "c1"); !errors.Is(err, ErrJobNotCancellable) {
		t.Fatalf("err = %v", err)
	}
}

func TestGetCrawlTimestamps(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"processing","stop_reason":null,"pages":{"discovered":4},"depth_reached":1,"total_cost":2,
			"created_at":"2026-09-28T10:00:00Z","updated_at":"2026-09-28T10:00:05Z"}`)
	})
	status, err := client.GetCrawl(context.Background(), "c1")
	if err != nil || status.StopReason != "" || status.UpdatedAt.Sub(status.CreatedAt) != 5*time.Second {
		t.Fatalf("status=%+v err=%v", status, err)
	}
}

func TestEmptyJobFailsWithMissingTarget(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if urls, ok := readBody(t, r)["attributes"].(map[string]any)["urls"].([]any); !ok || len(urls) != 0 {
			t.Errorf("urls = %v", urls)
		}
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"code":"MISSING_TARGET","message":"target field is required"}`)
	})
	_, err := client.CreateJob(context.Background(), &JobRequest{URLs: []string{}})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Code != "MISSING_TARGET" {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, ErrMissingTarget) {
		t.Fatalf("err = %v does not match ErrMissingTarget", err)
	}
	if errors.Is(err, ErrInvalidAttributes) || errors.Is(err, ErrJobRequiresMultipleTargets) {
		t.Fatalf("err = %v matches a sentinel it should not", err)
	}
}

func TestNewAPIErrorCodesMatchTheirSentinels(t *testing.T) {
	cases := []struct {
		status int
		code   string
		want   error
	}{
		{http.StatusBadRequest, "MISSING_TARGET", ErrMissingTarget},
		{http.StatusForbidden, "FORBIDDEN", ErrForbidden},
		{http.StatusConflict, "TASK_ALREADY_EXISTS", ErrTaskAlreadyExists},
		{http.StatusConflict, "JOB_ALREADY_EXISTS", ErrJobAlreadyExists},
	}
	all := []error{ErrMissingTarget, ErrForbidden, ErrTaskAlreadyExists, ErrJobAlreadyExists, ErrInvalidAttributes, ErrUnauthorized}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			var calls atomic.Int32
			client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				io.WriteString(w, `{"code":"`+tc.code+`","message":"refused"}`)
			})
			_, err := client.Scrape(context.Background(), &ScrapeRequest{URL: "https://example.com"})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != tc.status || apiErr.Code != tc.code {
				t.Fatalf("err = %v", err)
			}
			for _, sentinel := range all {
				if got := errors.Is(err, sentinel); got != (sentinel == tc.want) {
					t.Errorf("errors.Is(%v, %v) = %v", err, sentinel, got)
				}
			}
			if calls.Load() != 1 {
				t.Errorf("calls = %d, a %d is not retried", calls.Load(), tc.status)
			}
		})
	}
}

func TestResultCarriesTheTaskInput(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tasks_count":3,"tasks_failed":1,"tasks_result":[
			{"id":"t1","status":"completed","url":"https://a.io/1","credits_used":1,"result":{"data":"one"}},
			{"id":"t2","status":"pending","query":"best crm","credits_used":0,"result":{"status":"pending"}},
			{"id":"t3","status":"failed","engine":"perplexity","prompt":"best crm?","credits_used":0,
				"result":{"status":"failed","error_detail":"engine error"}}]}`)
	})
	results, err := client.JobResults(context.Background(), "j1")
	if err != nil || len(results.Tasks) != 3 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	got := [][3]string{}
	for _, task := range results.Tasks {
		got = append(got, [3]string{task.URL, task.Query, task.Prompt})
	}
	want := [][3]string{{"https://a.io/1", "", ""}, {"", "best crm", ""}, {"", "", "best crm?"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("inputs = %q", got)
	}

	var page CrawlPage
	if err := json.Unmarshal([]byte(`{"url":"https://a.io/x","depth":1,"task_id":"p1","status":"completed","result":{"data":"x"}}`), &page); err != nil {
		t.Fatal(err)
	}
	if page.URL != "https://a.io/x" || page.Result.URL != "" {
		t.Fatalf("crawl page url = %q, result url = %q", page.URL, page.Result.URL)
	}
}

func TestListJobsSendsFiltersAndDecodesThePage(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/job" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.URL.RawQuery; got != "end_date=2026-09-30&limit=20&start_date=2026-09-01&status=completed&type=crawl" {
			t.Errorf("query = %s", got)
		}
		io.WriteString(w, `{"jobs":[{"id":"job-1","type":"crawl","status":"completed","tasks_count":3,"tasks_done":3,"total_cost":3,"created_at":"2026-09-29T10:00:00Z","updated_at":"2026-09-29T10:04:31Z"}],"next_cursor":"c2"}`)
	})
	page, err := client.ListJobs(context.Background(), &ListOptions{
		Status: StatusCompleted,
		Type:   "crawl",
		Start:  time.Date(2026, 9, 1, 23, 30, 0, 0, time.UTC),
		End:    time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC),
		Limit:  20,
	})
	if err != nil {
		t.Fatal(err)
	}
	job := page.Jobs[0]
	if page.NextCursor != "c2" || job.ID != "job-1" || job.Type != "crawl" || !job.Status.Done() || job.TotalCost != 3 || job.CreatedAt.IsZero() {
		t.Fatalf("page = %+v job = %+v", page, job)
	}
}

func TestListTasksFiltersByJob(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/task" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.URL.RawQuery; got != "cursor=c1&job_id=job-1&status=failed" {
			t.Errorf("query = %s", got)
		}
		io.WriteString(w, `{"tasks":[{"id":"t1","job_id":"job-1","type":"unlocker","status":"failed","url":"https://a.test","credit_cost":1,"created_at":"2026-09-29T10:00:00Z","failed_at":"2026-09-29T10:00:04Z"},{"id":"t2","job_id":null,"type":"llm_scraping","status":"completed","credit_cost":100,"created_at":"2026-09-29T10:00:00Z"}]}`)
	})
	page, err := client.ListTasks(context.Background(), &ListTasksOptions{
		ListOptions: ListOptions{Status: StatusFailed, Cursor: "c1"},
		JobID:       "job-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor != "" || len(page.Tasks) != 2 || page.Tasks[0].FailedAt == nil || page.Tasks[1].JobID != "" || page.Tasks[1].ProcessedAt != nil {
		t.Fatalf("page = %+v", page)
	}
}

func TestListWithNilOptionsSendsNoQuery(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		io.WriteString(w, `{"tasks":[]}`)
	})
	if _, err := client.ListTasks(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestTransactionsPagesAndSums(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/@me/transactions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if got := r.URL.RawQuery; got != "limit=50&operation=refund&page=2" {
			t.Errorf("query = %s", got)
		}
		io.WriteString(w, `{"transactions":[{"id":7,"amount":100,"plan_amount":60,"operation":"refund","reference_type":"task_id","reference_id":"t1","balance_after":4820,"created_at":"2026-09-29T09:58:40Z"}],"total_count":1,"sums":[{"operation":"refund","total":100,"count":1}]}`)
	})
	page, err := client.Transactions(context.Background(), &TransactionsOptions{Operation: "refund", Page: 2, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	tx := page.Transactions[0]
	if tx.PlanAmount != 60 {
		t.Fatalf("plan amount = %d", tx.PlanAmount)
	}
	if tx.BalanceAfter == nil || *tx.BalanceAfter != 4820 || page.TotalCount != 1 || page.Sums[0].Total != 100 {
		t.Fatalf("page = %+v", page)
	}
}

func TestAnalyticsDecodesTheBreakdowns(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/task/analytics/dashboard" || r.URL.RawQuery != "interval=weekly&module=unlocker" {
			t.Errorf("url = %s", r.URL)
		}
		io.WriteString(w, `{"summary":{"total_tasks":4,"avg_credits_per_request":2.5,"previous_period":{"credits_used":8,"credits_used_change":25}},"by_module":[{"module":"unlocker","total":4,"success_rate":75,"status_codes":[{"status_code":0,"count":1,"failed":1}]}],"by_status_code":[{"status_code":0,"count":1,"failed":1}]}`)
	})
	a, err := client.Analytics(context.Background(), &AnalyticsOptions{Interval: "weekly", Module: "unlocker"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Summary.AvgCreditsPerRequest != 2.5 || a.Summary.PreviousPeriod == nil || a.Summary.PreviousPeriod.CreditsUsedChange != 25 {
		t.Fatalf("summary = %+v", a.Summary)
	}
	if a.ByModule[0].SuccessRate != 75 || a.ByModule[0].Total != 4 || a.ByModule[0].StatusCodes[0].Failed != 1 || a.ByStatusCode[0].StatusCode != 0 {
		t.Fatalf("analytics = %+v", a)
	}
}

func TestInvalidQueryParamMatchesItsSentinel(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"code":"INVALID_QUERY_PARAM","message":"limit, page and job_id must be valid values"}`)
	})
	_, err := client.ListJobs(context.Background(), &ListOptions{Limit: 5})
	if !errors.Is(err, ErrInvalidQueryParam) {
		t.Fatalf("err = %v", err)
	}
}

func TestSearchDecodesAIOverview(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["page"] != float64(3) || attrs["device"] != "desktop" || attrs["ai_overview"] != true {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"s2","status":"completed","credits_used":30,"result":{"data":{"page":3,
			"ai_overview":{"text":"CRMs","products":[{"title":"HubSpot","price":"$20","rating":4.5,"reviews":120}],
			"references":[{"title":"Best CRMs","url":"https://example.com/crm","redirect":"https://google.com/url?q=x"}]}}}}`)
	})
	res, err := client.Search(context.Background(), &SearchRequest{Query: "best crm", Page: 3, Device: DeviceDesktop, AIOverview: true})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Page       int         `json:"page"`
		AIOverview *AIOverview `json:"ai_overview"`
	}
	if err := res.Decode(&out); err != nil {
		t.Fatal(err)
	}
	ov := out.AIOverview
	if out.Page != 3 || ov == nil || ov.Text != "CRMs" || ov.Products[0].Reviews != 120 || ov.Products[0].Rating != 4.5 ||
		ov.References[0].URL != "https://example.com/crm" || ov.References[0].Redirect == "" {
		t.Fatalf("decoded = %+v %+v", out, ov)
	}
}

func TestSearchDecodesSearchResult(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"s3","status":"completed","status_code":200,"credits_used":30,"query":"best crm","result":{"data":{
			"query":"best crm","url":"https://www.google.com/search?q=best+crm&hl=en&gl=us&start=10",
			"start":10,"page":4,"total_pages":10,"missing_pages":[5,6],"missing_reason":"sign_in_required",
			"total_results":4870000000,
			"ai_overview":{"text":"A CRM keeps customer records [1].","references":[{"title":"Best CRMs","url":"https://example.com/crm"}]},
			"organic":[
				{"position":11,"title":"The 10 best CRMs","url":"https://example.com/best-crm","displayed_link":"example.com › best-crm",
					"source":"Example","date":"Nov 3, 2026","snippet":"We tested the best CRM software.","highlighted":["best CRM"],"page":2},
				{"position":21,"title":"CRM buyer's guide","redirect":"https://www.google.com/goto?url=x","page":3}],
			"places":[{"position":1,"title":"CRM Store","address":"1 Main St"}],
			"related_searches":[{"query":"best crm for small business","link":"https://www.google.com/search?q=best+crm+for+small+business"}]}}}`)
	})
	res, err := client.Search(context.Background(), &SearchRequest{Query: "best crm", Start: 10, Page: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Query != "best crm" {
		t.Errorf("envelope query = %q", res.Query)
	}
	var serp struct {
		SearchResult
		Places []struct{ Title, Address string } `json:"places"`
	}
	if err := res.Decode(&serp); err != nil {
		t.Fatal(err)
	}
	if serp.Query != "best crm" || serp.Start != 10 || serp.Page != 4 || serp.TotalPages != 10 || serp.TotalResults != 4870000000 ||
		!reflect.DeepEqual(serp.MissingPages, []int{5, 6}) || serp.MissingReason != "sign_in_required" {
		t.Errorf("search result = %+v", serp.SearchResult)
	}
	if ov := serp.AIOverview; ov == nil || ov.References[0].URL != "https://example.com/crm" {
		t.Errorf("ai overview = %+v", ov)
	}
	want := []OrganicResult{
		{Position: 11, Title: "The 10 best CRMs", URL: "https://example.com/best-crm", DisplayedLink: "example.com › best-crm",
			Source: "Example", Date: "Nov 3, 2026", Snippet: "We tested the best CRM software.", Highlighted: []string{"best CRM"}, Page: 2},
		{Position: 21, Title: "CRM buyer's guide", Redirect: "https://www.google.com/goto?url=x", Page: 3},
	}
	if !reflect.DeepEqual(serp.Organic, want) {
		t.Errorf("organic = %+v", serp.Organic)
	}
	if len(serp.Places) != 1 || serp.Places[0].Address != "1 Main St" {
		t.Errorf("embedding must leave other sections readable: %+v", serp.Places)
	}
}

func TestAskSendsDuckAIModelAndDecodesEngine(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["engine"] != "duck_ai" || attrs["model"] != "claude-haiku-4-5" {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","engine":"duck_ai","credits_used":100,
			"result":{"data":{"text":"HubSpot","citations":[]}}}`)
	})
	res, err := client.Ask(context.Background(), &AskRequest{Prompt: "best crm", Engine: EngineDuckAI, Model: "claude-haiku-4-5"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Engine != "duck_ai" {
		t.Errorf("Engine = %q", res.Engine)
	}
	var out struct{ Text string }
	if err := res.Decode(&out); err != nil || out.Text != "HubSpot" {
		t.Fatalf("decode: %+v %v", out, err)
	}
}

func TestAskOmitsEmptyModel(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if _, ok := attrs["model"]; ok {
			t.Errorf("empty model must be omitted: %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","credits_used":100,"result":{"data":"ok"}}`)
	})
	if _, err := client.Ask(context.Background(), &AskRequest{Prompt: "p", Engine: EngineOpenAI}); err != nil {
		t.Fatal(err)
	}
}

func TestCreateAskJobSendsModel(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["engine"] != "duck_ai" || attrs["model"] != "gpt-5.4-mini" {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"j3"}`)
	})
	id, err := client.CreateAskJob(context.Background(), &AskJobRequest{
		Prompts:    []string{"a", "b"},
		AskRequest: AskRequest{Engine: EngineDuckAI, Model: "gpt-5.4-mini"},
	})
	if err != nil || id != "j3" {
		t.Fatalf("id=%q err=%v", id, err)
	}
}

func TestServiceUnavailableIsRetried(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"code":"SERVICE_UNAVAILABLE","message":"store down"}`)
			return
		}
		io.WriteString(w, `{"id":"t1","status":"completed","credits_used":10,"result":{"data":{}}}`)
	})
	if _, err := client.Search(context.Background(), &SearchRequest{Query: "q"}); err != nil || calls.Load() != 2 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
	if !errors.Is(&APIError{StatusCode: 503, Code: "SERVICE_UNAVAILABLE"}, ErrServiceUnavailable) {
		t.Fatal("ErrServiceUnavailable does not match")
	}
}

func TestJobResultsFollowsEveryPage(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/job/j1/results" || r.URL.Query().Get("limit") != "100" {
			t.Errorf("got %s", r.URL)
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			io.WriteString(w, `{"tasks_count":3,"tasks_complete":3,"tasks_failed":0,"tasks_result":[{"id":"t1","status":"completed"},{"id":"t2","status":"completed"}],"next_cursor":"n1"}`)
		case "n1":
			io.WriteString(w, `{"tasks_count":3,"tasks_complete":3,"tasks_failed":0,"tasks_result":[{"id":"t3","status":"completed"}]}`)
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("cursor"))
		}
	})
	results, err := client.JobResults(context.Background(), "j1")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || len(results.Tasks) != 3 || results.Tasks[2].ID != "t3" || results.TasksCount != 3 {
		t.Fatalf("calls=%d results=%+v", calls.Load(), results)
	}
}

func TestJobResultsStopsOnRepeatedCursor(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tasks_count":1,"tasks_result":[{"id":"t1"}],"next_cursor":"same"}`)
	})
	if _, err := client.JobResults(context.Background(), "j1"); err == nil {
		t.Fatal("want an error on a repeated cursor")
	}
}

func TestJobResultsPageSendsCursorAndLimit(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") != "c1" || r.URL.Query().Get("limit") != "25" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		io.WriteString(w, `{"tasks_count":9,"tasks_result":[{"id":"t1"}],"next_cursor":"c2"}`)
	})
	page, err := client.JobResultsPage(context.Background(), "j1", "c1", 25)
	if err != nil || page.NextCursor != "c2" || page.TasksCount != 9 || len(page.Tasks) != 1 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
}

func TestExpiredResultMatchesErrResultExpired(t *testing.T) {
	var r Result
	raw := `{"id":"t1","status":"completed","credits_used":1,"result":{"status":"expired","error_detail":"gone"}}`
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	if !r.Expired() || r.Pending() {
		t.Fatalf("expired=%v pending=%v", r.Expired(), r.Pending())
	}
	var out map[string]any
	for name, err := range map[string]error{"Err": r.Err(), "Decode": r.Decode(&out)} {
		var apiErr *APIError
		if !errors.Is(err, ErrResultExpired) || errors.Is(err, ErrTaskFailed) || !errors.As(err, &apiErr) ||
			apiErr.Message != "gone" || apiErr.StatusCode != http.StatusGone {
			t.Errorf("%s = %v", name, err)
		}
	}
}

func TestExpiredEntriesReachErr(t *testing.T) {
	const expired = `"status":"completed","result":{"status":"expired","error_detail":"gone"}`
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/crawl/c1/results" {
			io.WriteString(w, `{"pages":[{"url":"https://a.io","task_id":"t1",`+expired+`}]}`)
			return
		}
		io.WriteString(w, `{"tasks_count":1,"tasks_result":[{"id":"t2",`+expired+`}]}`)
	})
	ctx := context.Background()
	pages := 0
	for page, err := range client.CrawlPages(ctx, "c1") {
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if !errors.Is(page.Err(), ErrResultExpired) {
			t.Fatalf("crawl page err = %v", page.Err())
		}
	}
	if pages != 1 {
		t.Fatalf("pages = %d", pages)
	}
	results, err := client.JobResults(ctx, "j1")
	if err != nil || len(results.Tasks) != 1 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	if !errors.Is(results.Tasks[0].Err(), ErrResultExpired) {
		t.Fatalf("job task err = %v", results.Tasks[0].Err())
	}
}

func TestUnavailableResultMatchesErrResultUnavailable(t *testing.T) {
	var r Result
	raw := `{"id":"t1","status":"completed","status_code":200,"credits_used":1,
		"result":{"status":"unavailable","error_detail":"the stored result could not be loaded"}}`
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	if !r.Unavailable() || r.Expired() || r.Pending() {
		t.Fatalf("unavailable=%v expired=%v pending=%v", r.Unavailable(), r.Expired(), r.Pending())
	}
	var out map[string]any
	for name, err := range map[string]error{"Err": r.Err(), "Decode": r.Decode(&out)} {
		var apiErr *APIError
		var taskErr *TaskError
		if !errors.Is(err, ErrResultUnavailable) || errors.Is(err, ErrResultExpired) || errors.Is(err, ErrTaskFailed) ||
			errors.As(err, &apiErr) || errors.As(err, &taskErr) {
			t.Errorf("%s = %v", name, err)
		}
		if err != nil && err.Error() != "datafuel: result unavailable: the stored result could not be loaded" {
			t.Errorf("%s message = %q", name, err)
		}
	}
	bare := &Result{Status: StatusCompleted, Payload: Payload{Status: statusUnavailable}}
	if err := bare.Err(); !errors.Is(err, ErrResultUnavailable) || err.Error() == ErrResultUnavailable.Error() {
		t.Fatalf("without error_detail Err = %v", err)
	}
}

func TestUnavailableEntriesReachErr(t *testing.T) {
	const unavailable = `"status":"completed","status_code":200,"credits_used":1,` +
		`"result":{"status":"unavailable","error_detail":"the stored result could not be loaded"}`
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/crawl/c1/results" {
			io.WriteString(w, `{"pages":[{"url":"https://a.io","task_id":"t1",`+unavailable+`},`+
				`{"url":"https://a.io/b","task_id":"t2","status":"completed","result":{"data":"# B"}}]}`)
			return
		}
		io.WriteString(w, `{"tasks_count":2,"tasks_complete":2,"tasks_result":[{"id":"t3",`+unavailable+`},`+
			`{"id":"t4","status":"completed","result":{"data":"# D"}}]}`)
	})
	ctx := context.Background()
	var pages []*CrawlPage
	for page, err := range client.CrawlPages(ctx, "c1") {
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, page)
	}
	if len(pages) != 2 || !errors.Is(pages[0].Err(), ErrResultUnavailable) || pages[0].StatusCode != 200 ||
		pages[1].Err() != nil || pages[1].Text() != "# B" {
		t.Fatalf("crawl pages = %+v %+v", pages[0], pages[1])
	}
	results, err := client.JobResults(ctx, "j1")
	if err != nil || len(results.Tasks) != 2 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	if !errors.Is(results.Tasks[0].Err(), ErrResultUnavailable) || results.Tasks[0].Pending() || results.Tasks[1].Err() != nil {
		t.Fatalf("job task errs = %v, %v", results.Tasks[0].Err(), results.Tasks[1].Err())
	}
}

func TestResultExpiredSentinel(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		io.WriteString(w, `{"code":"RESULT_EXPIRED","message":"expired"}`)
	})
	if _, err := client.GetTask(context.Background(), "t1"); !errors.Is(err, ErrResultExpired) {
		t.Fatalf("err = %v", err)
	}
}

func TestSearchSendsStartAndResolveURL(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["start"] != float64(10) || attrs["resolve_url"] != true {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{}}}`)
	})
	if _, err := client.Search(context.Background(), &SearchRequest{Query: "crm", Start: 10, ResolveURL: true}); err != nil {
		t.Fatal(err)
	}
}

func TestShoppingSearchSendsURLWithoutQuery(t *testing.T) {
	const product = "/search?ibp=oshop&prds=pid:1"
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if _, ok := attrs["query"]; ok || attrs["engine"] != "google_shopping" || attrs["url"] != product {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{}}}`)
	})
	if _, err := client.Search(context.Background(), &SearchRequest{Engine: SearchEngineShopping, URL: product}); err != nil {
		t.Fatal(err)
	}
}

func TestShoppingSearchJobSendsURLs(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if _, ok := attrs["queries"]; ok || attrs["engine"] != "google_shopping" || len(attrs["urls"].([]any)) != 2 {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"j1"}`)
	})
	_, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{
		URLs:          []string{"/search?ibp=oshop&prds=a", "/search?ibp=oshop&prds=b"},
		SearchRequest: SearchRequest{Engine: SearchEngineShopping},
	})
	if err != nil {
		t.Fatal(err)
	}
}

const mapsDataID = "0x89c2597777397641:0x4387a82ee10d3e3b"

func TestMapsSearchSendsFiltersAndDecodesPlaces(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		want := map[string]any{
			"query": "coffee", "engine": "google_maps", "location": "Austin, Texas",
			"zoom": float64(14), "start": float64(20), "min_rating": 4.5,
			"open_on_day": "monday", "open_at_hour": float64(0),
			"min_price": float64(10), "max_price": float64(30),
		}
		if !reflect.DeepEqual(attrs, want) {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{"places":[{"title":"Cafe","data_id":"`+mapsDataID+`",`+
			`"gps_coordinates":{"latitude":30.27,"longitude":-97.74},"booking_links":[{"source":"opentable.com","link":"https://o.test"}],`+
			`"accessibility":{"wheelchair_accessible_entrance":false}}]}}}`)
	})
	midnight := 0
	res, err := client.Search(context.Background(), &SearchRequest{
		Query: "coffee", Engine: SearchEngineMaps, Location: "Austin, Texas", Zoom: 14, Start: 20, MinRating: 4.5,
		OpenOnDay: "monday", OpenAtHour: &midnight, MinPrice: 10, MaxPrice: 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	var maps MapsResult
	if err := res.Decode(&maps); err != nil || len(maps.Places) != 1 {
		t.Fatalf("maps=%+v err=%v", maps, err)
	}
	place := maps.Places[0]
	if place.DataID != mapsDataID || place.GPSCoordinates.Latitude != 30.27 || place.BookingLinks[0].Source != "opentable.com" {
		t.Errorf("place = %+v", place)
	}
	if has, ok := place.Accessibility["wheelchair_accessible_entrance"]; !ok || has {
		t.Errorf("accessibility = %v", place.Accessibility)
	}
}

func TestMapsPlacePriceDecodes(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want *Price
	}{
		"object":        {`{"price":{"value":1234.5,"currency":"€","raw":"1.234,50 €"}}`, &Price{Value: 1234.5, Currency: "€", Raw: "1.234,50 €"}},
		"no currency":   {`{"price":{"value":87,"raw":"87"}}`, &Price{Value: 87, Raw: "87"}},
		"stored string": {`{"price":"$87"}`, &Price{Raw: "$87"}},
		"null":          {`{"price":null}`, nil},
		"absent":        {`{}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var place MapsPlace
			if err := json.Unmarshal([]byte(tc.body), &place); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(place.Price, tc.want) {
				t.Fatalf("price=%+v want=%+v", place.Price, tc.want)
			}
		})
	}
	var place MapsPlace
	if err := json.Unmarshal([]byte(`{"price":87}`), &place); err == nil {
		t.Fatal("a bare number decoded")
	}
}

func TestMapsReviewsSendNoQueryAndDecode(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		want := map[string]any{
			"engine": "google_maps_reviews", "data_id": mapsDataID, "sort_by": "newest",
			"topic_id": "t1", "num": float64(20), "next_page_token": "p1",
		}
		if !reflect.DeepEqual(attrs, want) {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{"topics":[{"keyword":"coffee","mentions":3,"id":"t2"}],`+
			`"reviews":[{"user":{"name":"Ann","reviews":3,"photos":0},"rating":5,"ratings":{"food":5},"details":{"meal_type":["Dinner"]},`+
			`"date":"2 weeks ago","likes":1,"response":{"snippet":"Thanks"}}],"next_page_token":"p2"}}}`)
	})
	res, err := client.Search(context.Background(), &SearchRequest{
		Engine: SearchEngineMapsReviews, DataID: mapsDataID, SortBy: "newest", TopicID: "t1", Num: 20, NextPageToken: "p1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var page MapsReviews
	if err := res.Decode(&page); err != nil || len(page.Reviews) != 1 || page.NextPageToken != "p2" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	review := page.Reviews[0]
	if page.Topics[0].ID != "t2" || review.User.Name != "Ann" || review.Ratings["food"] != 5 ||
		review.Details["meal_type"][0] != "Dinner" || review.Response.Snippet != "Thanks" {
		t.Errorf("page = %+v", page)
	}
}

func TestMapsPhotosSendPlaceIDs(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		want := map[string]any{
			"engine": "google_maps_photos", "place_id": "ChIJ1234567890",
			"ludocid": "4865468126347181627", "category_id": "CgIgAQ",
		}
		if !reflect.DeepEqual(attrs, want) {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{"photos":[{"thumbnail":"t","image":"i","video":"v"}]}}}`)
	})
	res, err := client.Search(context.Background(), &SearchRequest{
		Engine: SearchEngineMapsPhotos, PlaceID: "ChIJ1234567890", LudoCID: "4865468126347181627", CategoryID: "CgIgAQ",
	})
	if err != nil {
		t.Fatal(err)
	}
	var photos MapsPhotos
	if err := res.Decode(&photos); err != nil || len(photos.Photos) != 1 || photos.Photos[0].Video != "v" {
		t.Fatalf("photos=%+v err=%v", photos, err)
	}
}

func TestMapsSearchJobSendsQueries(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		want := map[string]any{"queries": []any{"coffee", "tea"}, "engine": "google_maps", "zoom": float64(12)}
		if !reflect.DeepEqual(attrs, want) {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"j1"}`)
	})
	_, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{
		Queries:       []string{"coffee", "tea"},
		SearchRequest: SearchRequest{Engine: SearchEngineMaps, Zoom: 12},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSearchJobRejectsSingleURL(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	})
	_, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{
		URLs:          []string{"/search?ibp=oshop&prds=a", "/search?ibp=oshop&prds=b"},
		SearchRequest: SearchRequest{Engine: SearchEngineShopping, URL: "/search?ibp=oshop&prds=c"},
	})
	if !errors.Is(err, ErrSearchJobURL) || calls.Load() != 0 {
		t.Fatalf("err=%v calls=%d", err, calls.Load())
	}
}

func TestSearchJobSendsURLsAndQueries(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		queries, _ := attrs["queries"].([]any)
		urls, _ := attrs["urls"].([]any)
		if len(queries) != 2 || len(urls) != 2 {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"j1"}`)
	})
	_, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{
		Queries: []string{"a", "b"},
		URLs:    []string{"/search?ibp=oshop&prds=a", "/search?ibp=oshop&prds=b"},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestShoppingSearchJobOmitsEmptyQueries(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if _, ok := attrs["queries"]; ok || len(attrs["urls"].([]any)) != 2 {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"j1"}`)
	})
	_, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{
		Queries:       []string{},
		URLs:          []string{"/search?ibp=oshop&prds=a", "/search?ibp=oshop&prds=b"},
		SearchRequest: SearchRequest{Engine: SearchEngineShopping},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSearchJobWithoutTargetStillSendsQueries(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		_, hasQueries := attrs["queries"]
		_, hasURLs := attrs["urls"]
		if !hasQueries || hasURLs {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"j1"}`)
	})
	if _, err := client.CreateSearchJob(context.Background(), &SearchJobRequest{}); err != nil {
		t.Fatal(err)
	}
}

func TestSearchSendsBothQueryAndURL(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		attrs := readBody(t, r)["attributes"].(map[string]any)
		if attrs["query"] != "crm" || attrs["url"] != "/search?ibp=oshop&prds=a" {
			t.Errorf("attributes = %v", attrs)
		}
		io.WriteString(w, `{"id":"t1","status":"completed","result":{"data":{}}}`)
	})
	if _, err := client.Search(context.Background(), &SearchRequest{Query: "crm", URL: "/search?ibp=oshop&prds=a"}); err != nil {
		t.Fatal(err)
	}
}

func TestCapabilitiesDecodeModels(t *testing.T) {
	client := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"modules":[],"engines":[{"name":"duck_ai","enabled":true,"models":["gpt-6-luna"]}]}`)
	})
	caps, err := client.Capabilities(context.Background())
	if err != nil || len(caps.Engines[0].Models) != 1 {
		t.Fatalf("caps=%+v err=%v", caps, err)
	}
}
