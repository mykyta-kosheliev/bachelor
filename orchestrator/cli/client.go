package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"orchestrator/model"
)

type apiClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

func newClient(options *globalOptions) *apiClient {
	return &apiClient{
		baseURL:    options.controller,
		token:      options.token,
		httpClient: &http.Client{Timeout: 30 * time.Second},
	}
}

func (client *apiClient) do(requestContext context.Context, method, path string, body io.Reader, contentType string, output any) error {
	request, err := http.NewRequestWithContext(requestContext, method, client.baseURL+path, body)
	if err != nil {
		return err
	}

	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}

	if client.token != "" {
		request.Header.Set("Authorization", "Bearer "+client.token)
	}

	response, err := client.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("cannot reach controller at %s: %w", client.baseURL, err)
	}
	defer response.Body.Close()

	if response.StatusCode/100 != 2 {
		var errorResponse model.ErrorResponse

		data, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		if json.Unmarshal(data, &errorResponse) != nil || errorResponse.Error == "" {
			errorResponse.Error = string(data)
		}

		return fmt.Errorf("%s (HTTP %d)", errorResponse.Error, response.StatusCode)
	}

	if output == nil {
		return nil
	}

	return json.NewDecoder(response.Body).Decode(output)
}

func (client *apiClient) get(requestContext context.Context, path string, output any) error {
	return client.do(requestContext, http.MethodGet, path, nil, "", output)
}

func escape(value string) string {
	return url.PathEscape(value)
}
