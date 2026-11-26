package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

var ErrBodyTooLarge = errors.New("response exceeds configured byte limit")

type HTTPError struct {
	Status     int
	RetryAfter time.Duration
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("source returned HTTP %d", e.Status)
}

func ResponseError(response *http.Response) error {
	wait := response.Header.Get("Retry-After")
	delay := time.Duration(0)
	if seconds, err := strconv.Atoi(wait); err == nil && seconds > 0 {
		delay = time.Duration(seconds) * time.Second
	} else if at, parseErr := http.ParseTime(wait); parseErr == nil {
		delay = max(0, time.Until(at))
	}

	return &HTTPError{Status: response.StatusCode, RetryAfter: delay}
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
		return result, errors.New("invalid public attachment URL")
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
