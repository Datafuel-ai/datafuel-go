package datafuel

import (
	"context"
	"encoding/json"
)

// Device is the device a search is made from.
type Device string

const (
	DeviceDesktop Device = "desktop"
	// DeviceMobile results carry no total_results.
	DeviceMobile Device = "mobile"
	// DeviceTablet is an Android tablet, or an iPad with OSIOS. Only an iPad
	// without ResolveURL gets total_results.
	DeviceTablet Device = "tablet"
)

// OS is the operating system of a DeviceMobile or DeviceTablet search.
type OS string

const (
	OSAndroid OS = "android"
	// OSIOS is an iPhone, or an iPad with DeviceTablet. An iPad gets the
	// desktop results, or the phone ones with ResolveURL.
	OSIOS OS = "ios"
)

// AIOverview is Google's AI overview, SearchResult.AIOverview when
// SearchRequest.AIOverview is set and Google showed one.
type AIOverview struct {
	Text       string                `json:"text"`
	Products   []AIOverviewProduct   `json:"products,omitempty"`
	References []AIOverviewReference `json:"references,omitempty"`
}

// AIOverviewProduct is a product card in an AI overview.
type AIOverviewProduct struct {
	Title   string  `json:"title"`
	Price   string  `json:"price,omitempty"`
	Source  string  `json:"source,omitempty"`
	Rating  float64 `json:"rating,omitempty"`
	Reviews int     `json:"reviews,omitempty"`
	Link    string  `json:"link,omitempty"`
}

// AIOverviewReference is a source cited by an AI overview.
type AIOverviewReference struct {
	Title    string `json:"title"`
	Source   string `json:"source,omitempty"`
	Snippet  string `json:"snippet,omitempty"`
	URL      string `json:"url,omitempty"`
	Redirect string `json:"redirect,omitempty"`
}

// SearchResult is the JSON result of SearchEngineGoogle. Organic spans every
// returned page with running positions; the other sections come from page 1.
// Only the main sections are typed: embed SearchResult in your own struct to
// read others, e.g. "places" or "knowledge_graph".
type SearchResult struct {
	Query string `json:"query"`
	URL   string `json:"url"`             // the Google URL that was fetched
	Start int    `json:"start,omitempty"` // SearchRequest.Start
	// Page is the number of the last page returned: Start/10 +
	// SearchRequest.Page when every requested page was served, lower when
	// Google's results end earlier.
	Page       int `json:"page,omitempty"`
	TotalPages int `json:"total_pages,omitempty"`
	// MissingPages are the requested pages that are not in the result, in
	// order. They are refunded. MissingReason says why: not_served, blocked,
	// timeout, no_more_results, or sign_in_required for pages 4 and later
	// that Google answered with its sign-in wall.
	MissingPages  []int  `json:"missing_pages,omitempty"`
	MissingReason string `json:"missing_reason,omitempty"`
	// TotalResults is Google's estimate; see DeviceMobile and DeviceTablet
	// for searches that get none.
	TotalResults int64           `json:"total_results,omitempty"`
	AIOverview   *AIOverview     `json:"ai_overview,omitempty"`
	Organic      []OrganicResult `json:"organic,omitempty"`
}

// OrganicResult is one organic result of a SearchResult.
type OrganicResult struct {
	Position      int      `json:"position"` // from Start + 1, across pages
	Title         string   `json:"title"`
	URL           string   `json:"url,omitempty"`
	DisplayedLink string   `json:"displayed_link,omitempty"`
	Source        string   `json:"source,omitempty"`
	Date          string   `json:"date,omitempty"`
	Snippet       string   `json:"snippet,omitempty"`
	Highlighted   []string `json:"highlighted,omitempty"`
	// Redirect is Google's /goto link, often the only link without
	// SearchRequest.ResolveURL.
	Redirect string `json:"redirect,omitempty"`
	Page     int    `json:"page"` // the results page the row was on, from 1
}

// MapsResult is the JSON result of SearchEngineMaps: Places, up to 20 a
// page, for a query, or Place for a lookup by id.
type MapsResult struct {
	Places []MapsPlace `json:"places,omitempty"`
	Place  *MapsPlace  `json:"place,omitempty"`
}

// MapsPlace is a place on Google Maps. Its DataID, LudoCID and PlaceID work
// as the ids of the Maps engines.
type MapsPlace struct {
	Title          string `json:"title"`
	DataID         string `json:"data_id"`
	LudoCID        string `json:"ludocid,omitempty"`
	PlaceID        string `json:"place_id,omitempty"`
	GPSCoordinates struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"gps_coordinates"`
	Rating  float64 `json:"rating,omitempty"`
	Reviews int     `json:"reviews,omitempty"` // number of reviews
	// Price is the nightly price of a hotel in a search, in the currency of
	// SearchRequest.Country; nil for other places.
	Price       *Price   `json:"price,omitempty"`
	Type        string   `json:"type,omitempty"`
	Types       []string `json:"types,omitempty"`
	Description string   `json:"description,omitempty"`
	Address     string   `json:"address,omitempty"`
	Country     string   `json:"country,omitempty"`   // e.g. "US"
	PlusCode    string   `json:"plus_code,omitempty"` // place lookups only
	OpenState   string   `json:"open_state,omitempty"`
	// Hours holds one map per day, day name to opening span as shown.
	Hours     []map[string]string `json:"hours,omitempty"`
	Phone     string              `json:"phone,omitempty"`
	Website   string              `json:"website,omitempty"`
	Amenities []string            `json:"amenities,omitempty"` // hotels only
	// BookingLinks are reservation and online ordering links.
	BookingLinks []struct {
		Source string `json:"source"`
		Link   string `json:"link"`
	} `json:"booking_links,omitempty"`
	// Accessibility is false for a feature Google says the place lacks; a
	// missing key means Google does not say.
	Accessibility map[string]bool `json:"accessibility,omitempty"`
	Thumbnail     string          `json:"thumbnail,omitempty"`
}

// Price is an amount as Google shows it.
type Price struct {
	Value    float64 `json:"value"`
	Currency string  `json:"currency,omitempty"` // symbol or code as shown, e.g. "$"
	Raw      string  `json:"raw"`                // e.g. "$87"
}

// UnmarshalJSON also accepts a plain string, as in Maps results stored up to
// 2026-12-22: only Raw is set then.
func (p *Price) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		*p = Price{}
		return json.Unmarshal(b, &p.Raw)
	}
	type plain Price
	return json.Unmarshal(b, (*plain)(p))
}

// MapsReviews is the JSON result of SearchEngineMapsReviews. PlaceInfo and
// Topics come with the first page; NextPageToken is empty on the last.
type MapsReviews struct {
	PlaceInfo *struct {
		Title   string  `json:"title,omitempty"`
		Address string  `json:"address,omitempty"`
		Rating  float64 `json:"rating,omitempty"`
		Reviews int     `json:"reviews,omitempty"`
	} `json:"place_info,omitempty"`
	Topics []struct {
		Keyword  string `json:"keyword"`
		Mentions int    `json:"mentions"`
		ID       string `json:"id"` // pass it as SearchRequest.TopicID
	} `json:"topics,omitempty"`
	Reviews       []MapsReview `json:"reviews"`
	NextPageToken string       `json:"next_page_token,omitempty"`
}

// MapsReview is one Google Maps review.
type MapsReview struct {
	ID   string `json:"id,omitempty"`
	Link string `json:"link,omitempty"`
	User struct {
		Name      string `json:"name"`
		Link      string `json:"link,omitempty"`
		Thumbnail string `json:"thumbnail,omitempty"`
		Reviews   int    `json:"reviews"`
		Photos    int    `json:"photos"`
	} `json:"user"`
	Rating float64 `json:"rating"`
	// Ratings are scores from 1 to 5 per aspect, e.g. "food" or "rooms".
	Ratings map[string]float64 `json:"ratings,omitempty"`
	// Details are the reviewer's other answers, e.g. "price_range" or
	// "meal_type". The keys vary by type of place.
	Details  map[string][]string `json:"details,omitempty"`
	Date     string              `json:"date"`               // as shown, e.g. "2 weeks ago"
	ISODate  string              `json:"iso_date,omitempty"` // RFC 3339
	Snippet  string              `json:"snippet,omitempty"`  // the reviewer's own text, not Google's translation
	Likes    int                 `json:"likes"`
	Images   []string            `json:"images,omitempty"`
	Videos   []string            `json:"videos,omitempty"` // mp4
	Response *struct {
		Date    string `json:"date,omitempty"`
		Snippet string `json:"snippet"`
	} `json:"response,omitempty"` // the owner's reply
}

// MapsPhotos is the JSON result of SearchEngineMapsPhotos, 20 photos a
// page; NextPageToken is empty on the last.
type MapsPhotos struct {
	Photos []struct {
		Thumbnail string `json:"thumbnail"`
		Image     string `json:"image"`           // original size
		Video     string `json:"video,omitempty"` // 360p mp4, videos only
	} `json:"photos"`
	NextPageToken string `json:"next_page_token,omitempty"`
}

type SearchEngine string

const (
	// SearchEngineGoogle is the web search, decoded into [SearchResult].
	SearchEngineGoogle SearchEngine = "google_search"
	// SearchEngineShopping reads one product page at URL. It takes Country,
	// Language, GoogleDomain and Format, and rejects the web search options.
	SearchEngineShopping SearchEngine = "google_shopping"

	// SearchEngineMaps finds places on Google Maps for Query, decoded into
	// [MapsResult], or looks up one place by DataID, PlaceID or LudoCID.
	// The Maps engines return one page for 10 credits and ignore Page,
	// Device and the web search options.
	SearchEngineMaps SearchEngine = "google_maps"
	// SearchEngineMapsReviews returns the reviews of the place given by
	// DataID, PlaceID or LudoCID, decoded into [MapsReviews].
	SearchEngineMapsReviews SearchEngine = "google_maps_reviews"
	// SearchEngineMapsPhotos returns the photos of that place, decoded into
	// [MapsPhotos].
	SearchEngineMapsPhotos SearchEngine = "google_maps_photos"
)

// SearchRequest is a Google search (task type serp). Location, UULE and
// Lat/Lon are mutually exclusive; Radius needs one of them. The result is
// JSON by default, read it with Result.Decode, e.g. into a [SearchResult].
type SearchRequest struct {
	Query string `json:"query,omitempty"`
	// Engine is SearchEngineGoogle (default), SearchEngineShopping,
	// SearchEngineMaps, SearchEngineMapsReviews or SearchEngineMapsPhotos.
	Engine SearchEngine `json:"engine,omitempty"`
	// URL is the product page for SearchEngineShopping: a /search link with
	// ibp=oshop and prds, e.g. a product_grids link. Set it instead of Query.
	URL string `json:"url,omitempty"`

	Country      string `json:"country,omitempty"`  // gl, e.g. "us"
	Language     string `json:"language,omitempty"` // hl, e.g. "en"
	Location     string `json:"location,omitempty"` // e.g. "Austin, Texas, United States"
	GoogleDomain string `json:"google_domain,omitempty"`

	// Page is how many result pages to fetch, default 1. They come back
	// merged into one organic list with running positions; the other
	// sections come from page 1. The API caps it at 10 and rejects a
	// negative value. Each page costs 10 credits; pages Google did not serve
	// are refunded and listed in SearchResult.MissingPages.
	Page int `json:"page,omitempty"`
	// Start is the result offset of the first page, a multiple of 10 up to
	// 90: Start 10 with Page 1 returns page 2 only. Page is capped at
	// 10 - Start/10, and the cap also sets what is billed: Start 50 with
	// Page 10 returns and bills 5 pages. Pages from separate requests can
	// repeat or miss results; for one consistent list use Page. On a
	// SearchEngineMaps search it is 0, 20, 40 ... 100.
	Start int `json:"start,omitempty"`

	UULE   string   `json:"uule,omitempty"`
	Lat    *float64 `json:"lat,omitempty"`
	Lon    *float64 `json:"lon,omitempty"`
	Radius int      `json:"radius,omitempty"` // max 1000

	CR      string `json:"cr,omitempty"`
	LR      string `json:"lr,omitempty"`
	TBS     string `json:"tbs,omitempty"`
	Safe    string `json:"safe,omitempty"` // active or off
	NFPR    *bool  `json:"nfpr,omitempty"`
	Filter  *bool  `json:"filter,omitempty"`
	UDS     string `json:"uds,omitempty"`
	KGMID   string `json:"kgmid,omitempty"`
	SI      string `json:"si,omitempty"`
	LudoCID string `json:"ludocid,omitempty"` // Google CID of a place, digits only
	LSig    string `json:"lsig,omitempty"`
	IBP     string `json:"ibp,omitempty"`

	// DataID, PlaceID and LudoCID name a place on the Maps engines; with
	// one, SearchEngineMaps looks up that place and ignores Query. DataID
	// wins, then LudoCID, then PlaceID. A digits-only PlaceID, such as the
	// place_id of a google_search place, is used as LudoCID. A Maps job
	// ignores them.
	DataID  string `json:"data_id,omitempty"`  // e.g. "0x89c2597777397641:0x4387a82ee10d3e3b"
	PlaceID string `json:"place_id,omitempty"` // e.g. "ChIJ..."

	// SearchEngineMaps search only. OpenState wins over OpenOnDay and
	// OpenAtHour. MinPrice and MaxPrice are Google's price bands, 1 or 10,
	// 20 ... 100, in the local currency of the searched area; leave
	// MaxPrice at 0 for no upper bound.
	Zoom       float64 `json:"zoom,omitempty"`         // 3 to 21, default 15
	MinRating  float64 `json:"min_rating,omitempty"`   // 3.5, 4 or 4.5
	OpenState  string  `json:"open_state,omitempty"`   // open_now or open_24h
	OpenOnDay  string  `json:"open_on_day,omitempty"`  // sunday ... saturday
	OpenAtHour *int    `json:"open_at_hour,omitempty"` // 0 to 23, local time, on OpenOnDay
	MinPrice   int     `json:"min_price,omitempty"`
	MaxPrice   int     `json:"max_price,omitempty"`

	// SearchEngineMapsReviews only. Query, when set, keeps the reviews
	// that contain it.
	SortBy  string `json:"sort_by,omitempty"`  // most_relevant (default), newest, highest_rating, lowest_rating
	TopicID string `json:"topic_id,omitempty"` // an ID from MapsReviews.Topics
	Num     int    `json:"num,omitempty"`      // reviews per page, 1 to 60, default 10

	CategoryID string `json:"category_id,omitempty"` // SearchEngineMapsPhotos: a photo category, default all
	// NextPageToken is the NextPageToken of the previous reviews or photos
	// page.
	NextPageToken string `json:"next_page_token,omitempty"`

	// Device is DeviceDesktop (default), DeviceMobile or DeviceTablet.
	Device Device `json:"device,omitempty"`
	// OS is OSAndroid (default) or OSIOS, ignored with DeviceDesktop.
	OS OS `json:"os,omitempty"`

	// AIOverview asks for Google's AI overview too, returned as the
	// "ai_overview" key of the result; decode it into an [AIOverview].
	AIOverview bool `json:"ai_overview,omitempty"`

	// ResolveURL resolves Google's /goto links to their targets, a few
	// seconds more. Without it most results carry only "redirect".
	ResolveURL bool `json:"resolve_url,omitempty"`

	// ProxyCountry is accepted but not used yet: searches leave through
	// DataFuel's own pool. Target a market with Country and Language.
	ProxyCountry string `json:"proxy_country,omitempty"`
	// Format is FormatJSON (default), FormatHTML or FormatMarkdown.
	Format Format `json:"result_format,omitempty"`

	IdempotencyKey string `json:"-"`
}

// SearchJobRequest sends a batch of 1 to 10,000 Queries, or URLs with
// SearchEngineShopping. SearchEngineMaps runs one Maps search per query;
// the reviews and photos engines have no job form.
type SearchJobRequest struct {
	Queries []string
	// URLs are the product pages for SearchEngineShopping, instead of Queries.
	URLs          []string
	Sequential    bool
	Webhook       *Webhook
	SearchRequest // Query is ignored; URL returns ErrSearchJobURL
}

// Search runs one Google search and returns the results page.
func (c *Client) Search(ctx context.Context, req *SearchRequest) (*Result, error) {
	if req == nil {
		return nil, ErrNilRequest
	}
	attrs, err := toAttrs(req)
	if err != nil {
		return nil, err
	}
	return c.runTask(ctx, "/task", envelope{Type: "serp", Attributes: attrs}, req.IdempotencyKey)
}

// CreateSearchJob queues a batch of searches and returns the job ID.
func (c *Client) CreateSearchJob(ctx context.Context, req *SearchJobRequest) (string, error) {
	if req == nil {
		return "", ErrNilRequest
	}
	if req.URL != "" {
		return "", ErrSearchJobURL
	}
	attrs, err := toAttrs(&req.SearchRequest)
	if err != nil {
		return "", err
	}
	delete(attrs, "query")
	if len(req.URLs) > 0 {
		attrs["urls"] = req.URLs
	}
	if len(req.Queries) > 0 || len(req.URLs) == 0 {
		attrs["queries"] = req.Queries
	}
	return c.createJob(ctx, envelope{Type: "serp", Webhook: req.Webhook, Attributes: attrs}, req.Sequential, req.IdempotencyKey)
}
