package payment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// ErrPrincipalTimeout: principal tidak menjawab tepat waktu.
// Ini BUKAN kegagalan pembayaran; status harus tetap PENDING.
var ErrPrincipalTimeout = errors.New("principal timeout")

// PrincipalRequest adalah body POST /principal/payments.
type PrincipalRequest struct {
	Reference string `json:"reference"`
	BillID    string `json:"billId"`
	Amount    int64  `json:"amount"`
}

// PrincipalResponse adalah response langsung dari principal.
type PrincipalResponse struct {
	Reference string `json:"reference"`
	Status    Status `json:"status"`
	Amount    int64  `json:"amount"`
}

// PrincipalClient adalah dependency eksternal, jadi dibuat interface supaya
// bisa diganti saat test.
type PrincipalClient interface {
	Pay(ctx context.Context, req PrincipalRequest) (PrincipalResponse, error)
}

// HTTPPrincipalClient memanggil principal lewat HTTP.
type HTTPPrincipalClient struct {
	baseURL string
	timeout time.Duration
	client  *http.Client
}

func NewHTTPPrincipalClient(baseURL string, timeout time.Duration) *HTTPPrincipalClient {
	return &HTTPPrincipalClient{
		baseURL: baseURL,
		timeout: timeout,
		client:  &http.Client{},
	}
}

func (c *HTTPPrincipalClient) Pay(ctx context.Context, req PrincipalRequest) (PrincipalResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	body, err := json.Marshal(req)
	if err != nil {
		return PrincipalResponse{}, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/principal/payments", bytes.NewReader(body))
	if err != nil {
		return PrincipalResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return PrincipalResponse{}, ErrPrincipalTimeout
		}
		return PrincipalResponse{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return PrincipalResponse{}, fmt.Errorf("principal returned HTTP %d", resp.StatusCode)
	}

	var out PrincipalResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return PrincipalResponse{}, ErrPrincipalTimeout
		}
		return PrincipalResponse{}, fmt.Errorf("decode principal response: %w", err)
	}
	if out.Reference != req.Reference || out.Amount != req.Amount {
		return PrincipalResponse{}, fmt.Errorf("principal response does not match request (reference %q, amount %d)", out.Reference, out.Amount)
	}
	return out, nil
}
