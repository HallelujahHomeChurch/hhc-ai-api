package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

// Visibility only. Never loads a database DSN or performs a generation.
func imageReady(env func(string) string) string {
	if env("AI_WEBUI_NATIVE_IMAGES") != "true" {
		return "disabled"
	}
	client, err := (&Client{}).WithPrimary(env("AI_OPENAI_PROXY_URL"), env("AI_OPENAI_API_KEY"), nativeImageModel)
	if err != nil {
		return "invalid"
	}
	return imageModelCheck(client)
}

func imageModelCheck(client *Client) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status := "unavailable"
	api := openai.NewModelService(client.primary.Options...)
	inspect := option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != "https://api.openai.com/v1/models/"+nativeImageModel {
			return nil, ErrUnavailable
		}
		res, err := next(req)
		if err != nil {
			return nil, ErrUnavailable
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			if res.StatusCode >= 100 && res.StatusCode <= 599 {
				status = "http_" + strconv.Itoa(res.StatusCode)
			}
			return nil, ErrUnavailable
		}
		const limit = 16 << 10
		raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
		var fields map[string]json.RawMessage
		var id string
		if err != nil || len(raw) > limit || !strictChatDecode(raw, &fields) || json.Unmarshal(fields["id"], &id) != nil || id != nativeImageModel {
			return nil, ErrUnavailable
		}
		res.Body = io.NopCloser(bytes.NewReader(raw))
		return res, nil
	})
	model, err := api.Get(ctx, nativeImageModel, inspect)
	if err == nil && ctx.Err() == nil && model != nil && model.ID == nativeImageModel {
		return "model_match"
	}
	return status
}
