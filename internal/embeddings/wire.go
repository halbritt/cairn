package embeddings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Request is the JSON input to the OpenAI-compatible embeddings endpoint.
type Request struct {
	Model          string   `json:"model,omitempty"`
	Input          []string `json:"input"`
	EncodingFormat string   `json:"encoding_format,omitempty"`
}

type components []float32

func (v *components) UnmarshalJSON(data []byte) error {
	// encoding/json otherwise treats a null component as zero.
	if bytes.Contains(data, []byte("null")) {
		return fmt.Errorf("null embedding component")
	}
	return json.Unmarshal(data, (*[]float32)(v))
}

// DecodeResponse returns vectors in input order and the optional model label.
// The label is server-supplied metadata.
func DecodeResponse(raw []byte, count int) ([][]float32, string, error) {
	var response struct {
		Model string `json:"model"`
		Data  []struct {
			Index     *int       `json:"index"`
			Embedding components `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		// Field names and invalid values can be supplied by the server.
		return nil, "", fmt.Errorf("invalid embeddings JSON")
	}
	if len(response.Data) != count {
		return nil, "", fmt.Errorf("endpoint returned %d embeddings for %d inputs", len(response.Data), count)
	}
	out := make([][]float32, count)
	for _, row := range response.Data {
		if row.Index == nil || *row.Index < 0 || *row.Index >= count || out[*row.Index] != nil || len(row.Embedding) == 0 {
			return nil, "", fmt.Errorf("endpoint returned an invalid embedding index or empty vector")
		}
		out[*row.Index] = row.Embedding
	}
	for _, vector := range out {
		if len(vector) != len(out[0]) {
			return nil, "", fmt.Errorf("endpoint returned embeddings of different widths")
		}
	}
	return out, response.Model, nil
}

// PostJSON is the single-request transport shared with the evaluator.
// The caller supplies the client's destination policy and handles status codes.
func PostJSON(ctx context.Context, client *http.Client, endpoint, key string, body []byte, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(raw)) > limit {
		return nil, resp.StatusCode, fmt.Errorf("response exceeds the byte limit")
	}
	return raw, resp.StatusCode, err
}

// RerankRequest is the wire input shared with retrieval evaluation.
type RerankRequest struct {
	Model     string   `json:"model,omitempty"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

// DecodeRerankResponse returns one score per document, in input order.
func DecodeRerankResponse(raw []byte, count int) ([]float64, string, error) {
	var response struct {
		Model   string `json:"model"`
		Results []struct {
			Index *int     `json:"index"`
			Score *float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, "", fmt.Errorf("invalid reranking JSON")
	}
	if len(response.Results) != count {
		return nil, "", fmt.Errorf("the reranker returned %d results for %d documents", len(response.Results), count)
	}
	out := make([]float64, count)
	seen := make([]bool, count)
	for _, res := range response.Results {
		if res.Index == nil || *res.Index < 0 || *res.Index >= count || seen[*res.Index] || res.Score == nil {
			return nil, "", fmt.Errorf("the reranker returned an invalid result")
		}
		seen[*res.Index] = true
		out[*res.Index] = *res.Score
	}
	return out, response.Model, nil
}
