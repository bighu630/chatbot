package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"chatbot/pkg/config"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"github.com/PaulSonOfLars/gotgbot/v2/ext"
)

func TestStickerNSFWCheckBatchFrames(t *testing.T) {
	var gotParts int
	var gotHeader string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("x-goog-api-key")
		var payload struct {
			Contents []struct {
				Parts []struct {
					Text       string `json:"text"`
					InlineData *struct {
						MimeType string `json:"mime_type"`
						Data     string `json:"data"`
					} `json:"inline_data"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Contents) != 1 {
			t.Fatalf("contents = %d", len(payload.Contents))
		}
		gotParts = len(payload.Contents[0].Parts)
		if payload.Contents[0].Parts[0].Text != stickerNSFWPrompt {
			t.Fatal("missing NSFW prompt")
		}
		if payload.Contents[0].Parts[1].InlineData == nil || payload.Contents[0].Parts[1].InlineData.MimeType != "image/jpeg" {
			t.Fatal("missing first frame inline data")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"{\"nsfw\":true}"}]}}]}`)
	}))
	defer server.Close()

	h := &stickerUploadHandler{
		geminiKey:  "test-key",
		nsfwURL:    server.URL,
		httpClient: server.Client(),
	}
	nsfw, err := h.isNSFW(preparedStickerImage{
		contentType: "image/webp",
		data:        []byte("dynamic"),
		frames:      [][]byte{[]byte("f1"), []byte("f2"), []byte("f3")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !nsfw {
		t.Fatal("expected NSFW verdict")
	}
	if gotHeader != "test-key" {
		t.Fatalf("api key header = %q", gotHeader)
	}
	if gotParts != 4 {
		t.Fatalf("parts = %d, want 1 prompt + 3 frames", gotParts)
	}
}

func TestStickerNSFWCheckStaticSafe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Contents []struct {
				Parts []struct {
					InlineData *struct {
						MimeType string `json:"mime_type"`
					} `json:"inline_data"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Contents[0].Parts) != 2 || payload.Contents[0].Parts[1].InlineData == nil || payload.Contents[0].Parts[1].InlineData.MimeType != "image/webp" {
			t.Fatal("expected static webp inline data")
		}
		io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"{\"nsfw\":false}"}]}}]}`)
	}))
	defer server.Close()
	h := &stickerUploadHandler{geminiKey: "k", nsfwURL: server.URL, httpClient: server.Client()}
	nsfw, err := h.isNSFW(preparedStickerImage{contentType: "image/webp", data: []byte("webp")})
	if err != nil {
		t.Fatal(err)
	}
	if nsfw {
		t.Fatal("expected safe verdict")
	}
}

func TestStickerNSFWCheckRequiresKey(t *testing.T) {
	h := &stickerUploadHandler{}
	if _, err := h.isNSFW(preparedStickerImage{contentType: "image/webp", data: []byte("x")}); err == nil {
		t.Fatal("expected error without gemini key")
	}
}

func TestStickerUploadStoreMarkAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sticker_uploads.json")
	store, err := newStickerUploadStore(path)
	if err != nil {
		t.Fatal(err)
	}

	store.Mark("unique-1", "processed", "uploaded")
	if !store.Has("unique-1") {
		t.Fatal("expected marked sticker to be recorded")
	}

	reloaded, err := newStickerUploadStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Has("unique-1") {
		t.Fatal("expected sticker record to survive reload")
	}
}

func TestStickerUploadQueueBatching(t *testing.T) {
	handler := &stickerUploadHandler{
		store:   &stickerUploadStore{records: map[string]stickerUploadRecord{}},
		queue:   make([]stickerUploadJob, 0, stickerUploadBatchSize),
		pending: make(map[string]struct{}),
	}

	for i := 0; i < stickerUploadBatchSize-1; i++ {
		if handler.enqueue(stickerUploadJob{fileUniqueID: string(rune('a' + i))}) {
			t.Fatal("expected queue below batch size not to flush")
		}
	}
	if !handler.enqueue(stickerUploadJob{fileUniqueID: "z"}) {
		t.Fatal("expected queue at batch size to flush")
	}

	batch := handler.takeBatch(false)
	if len(batch) != stickerUploadBatchSize {
		t.Fatalf("takeBatch len = %d, want %d", len(batch), stickerUploadBatchSize)
	}
}

func TestStickerShouldCollectFromChat(t *testing.T) {
	h := &stickerUploadHandler{
		adminIDs: buildAdminIDSet([]int64{10001}),
	}

	groupCtx := &ext.Context{
		EffectiveChat: &gotgbot.Chat{Type: "group"},
	}
	if !h.shouldCollectFromChat(groupCtx) {
		t.Fatal("expected group sticker to be collected")
	}

	adminPrivateCtx := &ext.Context{
		EffectiveChat:   &gotgbot.Chat{Type: "private"},
		EffectiveSender: &gotgbot.Sender{User: &gotgbot.User{Id: 10001}},
	}
	if !h.shouldCollectFromChat(adminPrivateCtx) {
		t.Fatal("expected admin private sticker to be collected")
	}

	nonAdminPrivateCtx := &ext.Context{
		EffectiveChat:   &gotgbot.Chat{Type: "private"},
		EffectiveSender: &gotgbot.Sender{User: &gotgbot.User{Id: 20002}},
	}
	if h.shouldCollectFromChat(nonAdminPrivateCtx) {
		t.Fatal("expected non-admin private sticker to be skipped")
	}
}

func TestStickerUploadIncludesTGStickerID(t *testing.T) {
	h := &stickerUploadHandler{
		cfg: config.EmotionConfig{APIBaseURL: "https://example.test", APIToken: "secret"},
		httpClient: &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/api/upload" {
				t.Fatalf("path = %q", r.URL.Path)
			}
			if r.Header.Get("Authorization") != "Bearer secret" {
				t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
			}
			if err := r.ParseMultipartForm(1024 * 1024); err != nil {
				t.Fatal(err)
			}
			if got := r.MultipartForm.Value["tg_file_id"]; len(got) != 1 || got[0] != "CAAC_STICKER" {
				t.Fatalf("tg_file_id = %#v", got)
			}
			if files := r.MultipartForm.File["image"]; len(files) != 1 {
				t.Fatalf("image count = %d", len(files))
			} else if got := files[0].Header.Get("Content-Type"); got != "image/png" {
				t.Fatalf("image content type = %q, want image/png", got)
			}
			return &http.Response{StatusCode: http.StatusCreated, Status: "201 Created", Body: io.NopCloser(strings.NewReader(`{"id":"1"}`))}, nil
		})},
	}
	err := h.uploadImages([]preparedStickerImage{
		{
			fileUniqueID: "unique",
			tgStickerID:  "CAAC_STICKER",
			name:         "unique.png",
			contentType:  "image/png",
			data:         []byte("png"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}
