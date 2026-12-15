package handler

import (
	"chatbot/internal/ai"
	"chatbot/internal/storage/model"
	"chatbot/pkg/config"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestEmotionReplyClientSearchImage(t *testing.T) {
	client := newEmotionReplyClient(config.EmotionConfig{Enable: true, APIBaseURL: "https://example.test", APIToken: "secret"})
	client.httpClient = &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/nearest" {
			t.Fatalf("path = %q, want /api/nearest", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("Authorization = %q", got)
		}
		var payload struct {
			Scores map[string]int `json:"scores"`
			N      int            `json:"n"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload.Scores["joy"] != 75 || payload.N != 10 {
			t.Fatalf("payload = %#v", payload)
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"results":[{"id":"1","image_url":"/api/images/1","tg_file_id":"CAAC123","distance":25}]}`))}, nil
	})}
	match, err := client.searchImage(ai.EmotionSearchParams{Scores: ai.EmotionScores{Joy: 0.75}})
	if err != nil {
		t.Fatal(err)
	}
	if match.imageURL != "https://example.test/api/images/1" || match.tgStickerID != "CAAC123" {
		t.Fatalf("match = %#v", match)
	}
}

func TestGroupEmotionNSFWApplyToSearchPayload(t *testing.T) {
	cfg := NewGroupEmotionNSFWConfig(&fakeGroupConfigRepo{
		records: map[int64]*model.GroupConfig{
			-1001: {ChatID: -1001, EmotionNSFWMode: intPtr(1)},
		},
	})
	params := ai.EmotionSearchParams{}
	mode := cfg.apply(&params, -1001)
	if mode != 1 {
		t.Fatalf("mode = %d, want 1", mode)
	}
	if params.IsNSFW == nil || !*params.IsNSFW {
		t.Fatalf("is_nsfw = %#v, want true", params.IsNSFW)
	}
}

func TestNewEmotionReplyClientDisabled(t *testing.T) {
	if client := newEmotionReplyClient(config.EmotionConfig{}); client != nil {
		t.Fatal("expected disabled emotion config to return nil client")
	}
}

func TestEmotionReplyFeatureEnabled(t *testing.T) {
	if !emotionReplyFeatureEnabled() {
		t.Fatal("expected emotion reply feature to be enabled")
	}
}

func TestBuildEmotionSearchParamsForNSFWOnly(t *testing.T) {
	params := buildEmotionSearchParamsForNSFWOnly()
	values := []float64{
		params.Scores.Joy,
		params.Scores.Anger,
		params.Scores.Sadness,
		params.Scores.Fear,
		params.Scores.Disgust,
		params.Scores.Surprise,
	}
	for _, value := range values {
		if value != 0 {
			t.Fatalf("value = %v, want 0", value)
		}
	}
	if params.TopK != 5 {
		t.Fatalf("top_k = %d, want 5", params.TopK)
	}
	if params.MaxDistance != 0 {
		t.Fatalf("max_distance = %v, want 0", params.MaxDistance)
	}
	if params.Source != "" {
		t.Fatalf("source = %q, want empty", params.Source)
	}
}

func TestBuildEmotionSearchParamsForNSFWOnlyJSON(t *testing.T) {
	params := buildEmotionSearchParamsForNSFWOnly()
	value := true
	params.IsNSFW = &value

	body, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if strings.Contains(got, "max_distance") {
		t.Fatalf("json = %s, should not contain max_distance", got)
	}
	if strings.Contains(got, "source") {
		t.Fatalf("json = %s, should not contain source", got)
	}
	if strings.Contains(got, "tags") {
		t.Fatalf("json = %s, should not contain tags", got)
	}
	if !strings.Contains(got, `"is_nsfw":true`) {
		t.Fatalf("json = %s, should contain is_nsfw true", got)
	}
}

func TestEmotionReplyClientSearchImageForcePhotoForNSFW(t *testing.T) {
	client := newEmotionReplyClient(config.EmotionConfig{Enable: true, APIBaseURL: "https://example.test", APIToken: "secret"})
	client.httpClient = &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"results":[{"id":"1","image_url":"/api/images/1","tg_file_id":"CAACNSFW","distance":25}]}`))}, nil
	})}
	match, err := client.searchImage(ai.EmotionSearchParams{})
	if err != nil {
		t.Fatal(err)
	}
	if match.imageURL != "https://example.test/api/images/1" || match.tgStickerID != "CAACNSFW" {
		t.Fatalf("match = %#v", match)
	}
}

func TestDownloadEmotionImage(t *testing.T) {
	client := newEmotionReplyClient(config.EmotionConfig{Enable: true, APIBaseURL: "https://example.test", APIToken: "secret"})
	client.httpClient = &http.Client{Transport: testRoundTripper(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("Authorization = %q", got)
		}
		if r.URL.String() != "https://example.test/api/images/1" {
			t.Fatalf("url = %q", r.URL.String())
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader("pngdata"))}, nil
	})}
	name, data, err := client.downloadEmotionImage("https://example.test/api/images/1")
	if err != nil {
		t.Fatal(err)
	}
	if name != "1" {
		t.Fatalf("name = %q, want 1", name)
	}
	if string(data) != "pngdata" {
		t.Fatalf("data = %q, want pngdata", string(data))
	}
}

func TestDeriveEmotionImageName(t *testing.T) {
	if got := deriveEmotionImageName("https://example.com/assets/emotion.png"); got != "emotion.png" {
		t.Fatalf("name = %q, want emotion.png", got)
	}
	if got := deriveEmotionImageName("https://example.com"); got != "emotion-image" {
		t.Fatalf("name = %q, want emotion-image", got)
	}
}
