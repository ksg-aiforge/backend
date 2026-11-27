package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

var (
	ErrBodyTooLarge             = errors.New("response exceeds configured byte limit")
	ErrAttachmentURLUnavailable = errors.New("public attachment URL unavailable")
	ErrInvalidAttachmentContent = errors.New("response is not a procurement attachment")
)

const defaultBodyLimit = 8 << 20

type HTTPError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("source returned HTTP %d", e.Status)
}

func ResponseError(response *http.Response) error {
	return &HTTPError{Status: response.StatusCode, RetryAfter: retryDelay(response)}
}

func retryDelay(response *http.Response) time.Duration {
	wait := response.Header.Get("Retry-After")
	delay := time.Duration(0)
	if seconds, err := strconv.Atoi(wait); err == nil && seconds > 0 {
		delay = time.Duration(seconds) * time.Second
	} else if at, parseErr := http.ParseTime(wait); parseErr == nil {
		delay = max(0, time.Until(at))
	}

	return delay
}

func ReadBody(reader io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if int64(len(body)) > limit {
		return body[:limit], ErrBodyTooLarge
	}
	if err != nil {
		return body, fmt.Errorf("reading source response: %w", err)
	}

	return body, nil
}

func Download(
	ctx context.Context, client *http.Client, input AttachmentRequest,
) (AttachmentResult, error) {

	var result AttachmentResult
	u, err := url.Parse(input.File.URL)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return result, ErrAttachmentURLUnavailable
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return result, errors.New("building attachment request")
	}
	if input.ETag != "" {
		req.Header.Set("If-None-Match", input.ETag)
	}
	if input.LastModified != "" {
		req.Header.Set("If-Modified-Since", input.LastModified)
	}

	response, err := client.Do(req)
	if err != nil {
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}

		return result, fmt.Errorf("requesting attachment: %w", err)
	}

	result.ETag = response.Header.Get("ETag")
	result.LastModified = response.Header.Get("Last-Modified")
	result.MediaType = response.Header.Get("Content-Type")
	result.ContentDisposition = response.Header.Get("Content-Disposition")

	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		if response.StatusCode == http.StatusNotModified {
			result.NotModified = true
			return result, nil
		}

		return result, ResponseError(response)
	}

	result.Body = response.Body
	return result, nil
}

type HTTPRequest struct {
	Method           string
	URL              *url.URL
	Body             []byte
	Headers          http.Header
	SuccessBodyLimit int64
}

func Fetch(ctx context.Context, client *http.Client, input HTTPRequest) (RawResponse, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, input.Method, input.URL.String(), bytes.NewReader(input.Body))
	if err != nil {
		return RawResponse{}, nil, errors.New("building marketplace request")
	}
	if len(input.Body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, values := range input.Headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	response, err := client.Do(req)
	if err != nil {
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}

		return RawResponse{}, nil, fmt.Errorf("requesting marketplace page: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	limit := int64(defaultBodyLimit)
	if response.StatusCode == http.StatusOK && input.SuccessBodyLimit > 0 {
		limit = input.SuccessBodyLimit
	}
	data, err := ReadBody(response.Body, limit)
	result := RawResponse{Data: data, MediaType: response.Header.Get("Content-Type")}
	if response.StatusCode != http.StatusOK {
		return result, response.Header, ResponseError(response)
	}

	return result, response.Header, err
}
