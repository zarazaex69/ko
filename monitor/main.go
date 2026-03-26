package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"kwork"
	"kwork/storage"

	"golang.org/x/net/proxy"
)

type TGUpdate struct {
	UpdateID int64  `json:"update_id"`
	Message  *TGMsg `json:"message"`
}

type TGMsg struct {
	Chat TGChat `json:"chat"`
	Text string `json:"text"`
}

type TGChat struct {
	ID int64 `json:"id"`
}

type Bot struct {
	token      string
	kw         *kwork.Client
	store      *storage.Store
	categoryID int
	interval   time.Duration
	httpClient *http.Client
}

func main() {
	token := os.Getenv("TG_BOT_TOKEN")
	if token == "" {
		log.Fatal("TG_BOT_TOKEN is required")
	}

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "./kwork_data"
	}

	intervalSec := 60
	if v := os.Getenv("POLL_INTERVAL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			intervalSec = n
		}
	}

	categoryID := kwork.CategoryScriptsBots
	if v := os.Getenv("KWORK_CATEGORY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			categoryID = n
		}
	}

	var cookies []*http.Cookie
	if v := os.Getenv("KWORK_COOKIES"); v != "" {
		for _, pair := range strings.Split(v, "; ") {
			parts := strings.SplitN(pair, "=", 2)
			if len(parts) == 2 {
				cookies = append(cookies, &http.Cookie{Name: parts[0], Value: parts[1]})
			}
		}
	}

	store, err := storage.Open(dbPath)
	if err != nil {
		log.Fatalf("open storage: %v", err)
	}
	defer func() { _ = store.Close() }()

	transport := buildTransport()
	httpClient := &http.Client{Timeout: 60 * time.Second, Transport: transport}
	kwHTTP := &http.Client{Timeout: 30 * time.Second, Transport: transport}

	bot := &Bot{
		token:      token,
		kw:         kwork.NewClient(kwork.WithCookies(cookies), kwork.WithHTTPClient(kwHTTP)),
		store:      store,
		categoryID: categoryID,
		interval:   time.Duration(intervalSec) * time.Second,
		httpClient: httpClient,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("shutdown signal received")
		cancel()
	}()

	log.Printf("bot started | category=%d interval=%ds db=%s", categoryID, intervalSec, dbPath)

	go bot.pollTelegram(ctx)
	bot.pollKwork(ctx)
}

func buildTransport() *http.Transport {
	proxyAddr := os.Getenv("ALL_PROXY")
	if proxyAddr == "" {
		proxyAddr = os.Getenv("all_proxy")
	}
	if proxyAddr == "" {
		proxyAddr = os.Getenv("HTTPS_PROXY")
	}
	if proxyAddr == "" {
		proxyAddr = os.Getenv("https_proxy")
	}

	if proxyAddr == "" {
		log.Println("[proxy] no proxy configured, direct connection")
		return &http.Transport{}
	}

	u, err := url.Parse(proxyAddr)
	if err != nil {
		log.Printf("[proxy] invalid proxy url %q: %v, using direct", proxyAddr, err)
		return &http.Transport{}
	}

	switch u.Scheme {
	case "socks5", "socks5h":
		dialer, err := proxy.SOCKS5("tcp", u.Host, nil, proxy.Direct)
		if err != nil {
			log.Fatalf("[proxy] socks5 dialer error: %v", err)
		}
		log.Printf("[proxy] using SOCKS5 proxy: %s", u.Host)
		return &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return dialer.Dial(network, addr)
			},
		}
	case "http", "https":
		log.Printf("[proxy] using HTTP proxy: %s", proxyAddr)
		return &http.Transport{
			Proxy: http.ProxyURL(u),
		}
	default:
		log.Printf("[proxy] unknown proxy scheme %q, using direct", u.Scheme)
		return &http.Transport{}
	}
}

func (b *Bot) pollTelegram(ctx context.Context) {
	var offset int64
	log.Println("[tg] starting telegram long-poll")

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		apiURL := fmt.Sprintf("https://api.telegram.org/bot%s/getUpdates?offset=%d&timeout=30", b.token, offset)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
		if err != nil {
			log.Printf("[tg] create request error: %v", err)
			time.Sleep(5 * time.Second)
			continue
		}

		resp, err := b.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[tg] poll error: %v", err)
			time.Sleep(5 * time.Second)
			continue
		}

		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		var result struct {
			OK     bool       `json:"ok"`
			Result []TGUpdate `json:"result"`
		}
		if err := json.Unmarshal(body, &result); err != nil {
			log.Printf("[tg] decode error: %v", err)
			time.Sleep(5 * time.Second)
			continue
		}

		for _, upd := range result.Result {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			if upd.Message == nil {
				continue
			}
			b.handleMessage(upd.Message)
		}
	}
}

func (b *Bot) handleMessage(msg *TGMsg) {
	chatID := msg.Chat.ID
	text := strings.TrimSpace(msg.Text)

	log.Printf("[tg] received from chat %d: %q", chatID, text)

	switch text {
	case "/start":
		if err := b.store.AddChatID(chatID); err != nil {
			log.Printf("[tg] store addChat error: %v", err)
			_ = b.sendMessage(chatID, "Ошибка подписки. Попробуйте позже.")
			return
		}
		log.Printf("[tg] chat %d subscribed", chatID)
		_ = b.sendMessage(chatID,
			"Привет! Бот запущен.\n\n"+
				"Я мониторю новые заказы на Kwork в категории \"Скрипты, боты и mini apps\" "+
				"и буду присылать уведомления о каждом новом заказе.\n\n"+
				"Команды:\n"+
				"/start - подписаться на уведомления\n"+
				"/stop - отписаться\n"+
				"/status - текущий статус бота")

	case "/stop":
		if err := b.store.RemoveChatID(chatID); err != nil {
			log.Printf("[tg] store removeChat error: %v", err)
		}
		log.Printf("[tg] chat %d unsubscribed", chatID)
		_ = b.sendMessage(chatID, "Вы отписались от уведомлений. /start чтобы подписаться снова.")

	case "/status":
		chats, _ := b.store.AllChatIDs()
		_ = b.sendMessage(chatID, fmt.Sprintf(
			"Категория: %d\nИнтервал опроса: %s\nПодписчиков: %d",
			b.categoryID, b.interval, len(chats)))

	default:
		_ = b.sendMessage(chatID, "Неизвестная команда. Доступные: /start /stop /status")
	}
}

func (b *Bot) pollKwork(ctx context.Context) {
	log.Println("[kwork] running initial fetch to seed seen database")

	wants, err := b.kw.FetchAllWants(ctx, b.categoryID)
	if err != nil {
		log.Printf("[kwork] initial fetch error: %v", err)
	} else {
		var newCount int
		ids := make([]int64, 0, len(wants))
		for _, w := range wants {
			has, _ := b.store.HasWant(w.ID)
			if !has {
				ids = append(ids, w.ID)
				newCount++
			}
		}
		if len(ids) > 0 {
			if err := b.store.MarkWants(ids); err != nil {
				log.Printf("[kwork] mark initial wants error: %v", err)
			}
		}
		log.Printf("[kwork] initial seed: %d total, %d new marked as seen", len(wants), newCount)
	}

	ticker := time.NewTicker(b.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("[kwork] stopping poller")
			return
		case <-ticker.C:
			b.checkNewWants(ctx)
		}
	}
}

func (b *Bot) checkNewWants(ctx context.Context) {
	log.Println("[kwork] checking for new wants...")

	wants, err := b.kw.FetchAllWants(ctx, b.categoryID)
	if err != nil {
		log.Printf("[kwork] fetch error: %v", err)
		return
	}

	log.Printf("[kwork] fetched %d wants total", len(wants))

	var newWants []kwork.Want
	for _, w := range wants {
		has, err := b.store.HasWant(w.ID)
		if err != nil {
			log.Printf("[kwork] store check error for %d: %v", w.ID, err)
			continue
		}
		if !has {
			newWants = append(newWants, w)
		}
	}

	if len(newWants) == 0 {
		log.Println("[kwork] no new wants found")
		return
	}

	log.Printf("[kwork] found %d new wants", len(newWants))

	chatIDs, err := b.store.AllChatIDs()
	if err != nil {
		log.Printf("[kwork] get chat ids error: %v", err)
		return
	}

	if len(chatIDs) == 0 {
		log.Println("[kwork] no subscribers, marking wants as seen anyway")
		ids := make([]int64, len(newWants))
		for i, w := range newWants {
			ids[i] = w.ID
		}
		_ = b.store.MarkWants(ids)
		return
	}

	for _, w := range newWants {
		msg := formatWant(w)
		for _, chatID := range chatIDs {
			if err := b.sendMessage(chatID, msg); err != nil {
				log.Printf("[tg] send to %d error (want %d): %v", chatID, w.ID, err)
			} else {
				log.Printf("[tg] sent want %d to chat %d", w.ID, chatID)
			}
		}
		if err := b.store.MarkWant(w.ID); err != nil {
			log.Printf("[kwork] mark want %d error: %v", w.ID, err)
		}
	}
}

func (b *Bot) sendMessage(chatID int64, text string) error {
	apiURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", b.token)
	data := url.Values{
		"chat_id":                  {strconv.FormatInt(chatID, 10)},
		"text":                     {text},
		"parse_mode":               {"HTML"},
		"disable_web_page_preview": {"true"},
	}
	resp, err := b.httpClient.PostForm(apiURL, data)
	if err != nil {
		return fmt.Errorf("post: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(raw))
	}
	return nil
}

func formatWant(w kwork.Want) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<b>%s</b>\n\n", escapeHTML(w.Name))
	fmt.Fprintf(&b, "Бюджет: %s руб.\n", w.PriceLimit)
	fmt.Fprintf(&b, "Срок: %s дн.\n", w.MaxDays)
	fmt.Fprintf(&b, "Предложений: %d\n", w.KworkCount)
	fmt.Fprintf(&b, "Статус: %s\n", w.AltStatusHint.Title)
	fmt.Fprintf(&b, "Заказчик: <a href=\"https://kwork.ru/user/%s\">%s</a>",
		w.User.Username, escapeHTML(w.User.Username))
	if w.User.Data.WantsHiredPercent != "" && w.User.Data.WantsHiredPercent != "0" {
		fmt.Fprintf(&b, " (нанимает %s%%)", w.User.Data.WantsHiredPercent)
	}
	b.WriteString("\n")

	desc := w.Description
	if len(desc) > 400 {
		desc = desc[:400] + "..."
	}
	fmt.Fprintf(&b, "\n%s\n", escapeHTML(desc))
	fmt.Fprintf(&b, "\n<a href=\"%s\">Открыть заказ</a>", w.WantURL())
	return b.String()
}

func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
