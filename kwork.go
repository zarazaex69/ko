package kwork

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"time"
)

type Client struct {
	httpClient *http.Client
	baseURL    string
	cookies    []*http.Cookie
	userAgent  string
}

type Option func(*Client)

func WithHTTPClient(c *http.Client) Option {
	return func(cl *Client) { cl.httpClient = c }
}

func WithCookies(cookies []*http.Cookie) Option {
	return func(cl *Client) { cl.cookies = cookies }
}

func WithUserAgent(ua string) Option {
	return func(cl *Client) { cl.userAgent = ua }
}

func NewClient(opts ...Option) *Client {
	c := &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		baseURL:    "https://kwork.ru",
		userAgent:  "Mozilla/5.0 (X11; Linux x86_64; rv:149.0) Gecko/20100101 Firefox/149.0",
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

type WantsResponse struct {
	Success bool      `json:"success"`
	Data    WantsData `json:"data"`
}

type WantsData struct {
	Pagination Pagination `json:"pagination"`
	Wants      []Want     `json:"wants"`
}

type Pagination struct {
	CurrentPage int    `json:"current_page"`
	LastPage    int    `json:"last_page"`
	PerPage     int    `json:"per_page"`
	Total       int    `json:"total"`
	From        int    `json:"from"`
	To          int    `json:"to"`
	Data        []Want `json:"data"`
}

type Want struct {
	ID            int64      `json:"id"`
	Status        string     `json:"status"`
	Name          string     `json:"name"`
	Description   string     `json:"description"`
	CategoryID    string     `json:"category_id"`
	PriceLimit    string     `json:"priceLimit"`
	MaxDays       string     `json:"max_days"`
	Lang          string     `json:"lang"`
	KworkCount    int        `json:"kwork_count"`
	ViewsDirty    string     `json:"views_dirty"`
	TimeLeft      string     `json:"timeLeft"`
	DateActive    string     `json:"date_active"`
	DateExpire    string     `json:"date_expire"`
	DateCreate    string     `json:"date_create"`
	IsWantActive  bool       `json:"isWantActive"`
	IsWantArchive bool       `json:"isWantArchive"`
	IsHigherPrice bool       `json:"isHigherPrice"`
	WantDates     WantDates  `json:"wantDates"`
	AltStatusHint StatusHint `json:"altStatusHint"`
	User          WantUser   `json:"user"`
	Files         []WantFile `json:"files"`
}

type WantDates struct {
	DateCreate string `json:"dateCreate"`
	DateActive string `json:"dateActive"`
	DateExpire string `json:"dateExpire"`
	DateReject string `json:"dateReject"`
}

type StatusHint struct {
	Color string `json:"color"`
	Title string `json:"title"`
}

type WantUser struct {
	UserID           int64     `json:"USERID"`
	Username         string    `json:"username"`
	ProfilePicture   string    `json:"profilepicture"`
	ProfilePicSrcSet string    `json:"profilePictureSrcSet"`
	Badges           []Badge   `json:"badges"`
	Data             UserStats `json:"data"`
}

type Badge struct {
	ID    int64     `json:"id"`
	Badge BadgeInfo `json:"badge"`
}

type BadgeInfo struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type UserStats struct {
	WantsCount        string `json:"wants_count"`
	WantsHiredPercent string `json:"wants_hired_percent"`
}

type WantFile struct {
	FID      int64  `json:"FID"`
	Fname    string `json:"fname"`
	Size     int64  `json:"size"`
	URL      string `json:"url"`
	MimeType string `json:"mime_type_id"`
}

func (c *Client) FetchWants(ctx context.Context, categoryID int, page int) (*WantsResponse, error) {
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	if err := writer.WriteField("fc", strconv.Itoa(categoryID)); err != nil {
		return nil, fmt.Errorf("write field fc: %w", err)
	}
	if err := writer.WriteField("page", strconv.Itoa(page)); err != nil {
		return nil, fmt.Errorf("write field page: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close multipart writer: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/projects", body)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", c.baseURL)
	req.Header.Set("Referer", fmt.Sprintf("%s/projects?fc=%d&page=%d", c.baseURL, categoryID, page))

	for _, cookie := range c.cookies {
		req.AddCookie(cookie)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("unexpected status %d: %s", resp.StatusCode, string(raw))
	}

	var result WantsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	if !result.Success {
		return nil, fmt.Errorf("kwork api returned success=false")
	}

	return &result, nil
}

func (c *Client) FetchAllWants(ctx context.Context, categoryID int) ([]Want, error) {
	var allWants []Want
	page := 1

	for {
		resp, err := c.FetchWants(ctx, categoryID, page)
		if err != nil {
			return allWants, fmt.Errorf("page %d: %w", page, err)
		}

		allWants = append(allWants, resp.Data.Wants...)

		if page >= resp.Data.Pagination.LastPage {
			break
		}
		page++
	}

	return allWants, nil
}

func (w *Want) PriceLimitFloat() float64 {
	v, _ := strconv.ParseFloat(w.PriceLimit, 64)
	return v
}

func (w *Want) ProfileURL() string {
	if w.User.Username == "" {
		return ""
	}
	return "https://kwork.ru/user/" + w.User.Username
}

func (w *Want) WantURL() string {
	return fmt.Sprintf("https://kwork.ru/projects/%d", w.ID)
}
