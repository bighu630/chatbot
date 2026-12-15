package handler

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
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

func testStickerJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStickerNSFWCheckBatchFrames(t *testing.T) {
	var gotModel string
	var gotHeader string
	var gotURL string
	var gotInputCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("Authorization")
		var payload struct {
			Model string `json:"model"`
			Input []struct {
				Type     string `json:"type"`
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		gotModel = payload.Model
		gotInputCount = len(payload.Input)
		if len(payload.Input) != 1 {
			t.Fatal("OpenAI moderation supports one image per request")
		}
		gotURL = payload.Input[0].ImageURL.URL
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"results":[{"categories":{"sexual":true,"sexual/minors":false}}]}`)
	}))
	defer server.Close()

	h := &stickerUploadHandler{
		moderationKey: "test-key",
		moderationURL: server.URL,
		httpClient:    server.Client(),
	}
	nsfw, err := h.isNSFW(preparedStickerImage{
		contentType: "image/webp",
		data:        []byte("dynamic"),
		frames:      [][]byte{testStickerJPEG(t), testStickerJPEG(t), testStickerJPEG(t)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !nsfw {
		t.Fatal("expected NSFW verdict")
	}
	if gotHeader != "Bearer test-key" {
		t.Fatalf("authorization header = %q", gotHeader)
	}
	if gotModel != defaultNSFWModel {
		t.Fatalf("model = %q, want %q", gotModel, defaultNSFWModel)
	}
	if gotInputCount != 1 {
		t.Fatalf("input count = %d", gotInputCount)
	}
	if !strings.HasPrefix(gotURL, "data:image/jpeg;base64,") {
		t.Fatalf("contact sheet data URL = %q", gotURL[:40])
	}
}

func TestStickerNSFWCheckStaticSafe(t *testing.T) {
	var gotURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Input []struct {
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		gotURL = payload.Input[0].ImageURL.URL
		io.WriteString(w, `{"results":[{"categories":{"sexual":false,"sexual/minors":false}}]}`)
	}))
	defer server.Close()
	h := &stickerUploadHandler{moderationKey: "k", moderationURL: server.URL, httpClient: server.Client()}
	nsfw, err := h.isNSFW(preparedStickerImage{contentType: "image/webp", data: []byte("webp")})
	if err != nil {
		t.Fatal(err)
	}
	if nsfw {
		t.Fatal("expected safe verdict")
	}
	if !strings.HasPrefix(gotURL, "data:image/webp;base64,") {
		t.Fatalf("static data URL = %q", gotURL)
	}
}

func TestStickerNSFWCheckRequiresKey(t *testing.T) {
	h := &stickerUploadHandler{}
	if _, err := h.isNSFW(preparedStickerImage{contentType: "image/webp", data: []byte("x")}); err == nil {
		t.Fatal("expected error without OpenAI moderation key")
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

func TestStickerUploadStoreNSFWStatus(t *testing.T) {
	store := &stickerUploadStore{records: map[string]stickerUploadRecord{}}
	store.Mark("processed-id", "processed", "uploaded")
	store.Mark("nsfw-id", "nsfw", "rejected")
	store.Mark("sha256:abc", "nsfw", "rejected")
	if store.IsNSFW("processed-id") {
		t.Fatal("processed record must not block uploads")
	}
	if !store.IsNSFW("nsfw-id") {
		t.Fatal("expected NSFW file_unique_id to be remembered")
	}
	if !store.IsNSFW("sha256:abc") {
		t.Fatal("expected NSFW content hash to be remembered")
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
