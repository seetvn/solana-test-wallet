package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"

	"github.com/gin-gonic/gin"
	"github.com/mr-tron/base58"
)

var client = rpc.New(rpc.DevNet_RPC)

func main() {
	r := gin.Default()
	r.POST("/init", handleInit)                  //implemented
	r.POST("/exchange_rate", handleExchangeRate) //	implemented
	r.POST("/balance", handleBalance)            // implemented
	r.Run()
}

func createWallet() (*solana.PrivateKey, solana.PublicKey) {
	// Generate a new random keypair
	privateKey, err := solana.NewRandomPrivateKey()
	if err != nil {
		panic(err)
	}
	// Get the public key from the private key
	publicKey := privateKey.PublicKey()
	return &privateKey, publicKey
}

func handleInit(c *gin.Context) {
	priv, pub := createWallet()
	resp := InitResponse{
		PublicKey:  pub.String(),
		PrivateKey: priv.String(),
	}
	c.JSON(http.StatusOK, resp)
}

func handleExchangeRate(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()

	rate, err := getExchangeRate(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			c.JSON(http.StatusGatewayTimeout, ExchangeRateResponse{Error: "request timed out"})
			return
		}
		c.JSON(http.StatusBadGateway, ExchangeRateResponse{Error: "failed to fetch price"})
		return
	}

	c.JSON(http.StatusOK, ExchangeRateResponse{SolEur: rate})
}

func getExchangeRate(ctx context.Context) (float64, error) {

	// set up the request
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.kraken.com/0/public/Ticker?pair=SOLEUR", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "sling-backend/1.0")

	httpClient := &http.Client{Timeout: 3 * time.Second}
	// do the request
	resp, err := httpClient.Do(req)

	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("kraken status %d", resp.StatusCode)
	}

	var payload struct {
		Error  []string `json:"error"`
		Result map[string]struct {
			P []string `json:"p"`
		} `json:"result"`
	}

	// decode the response + map onto paylaod
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, err
	}

	if len(payload.Error) > 0 {
		return 0, fmt.Errorf("kraken error: %v", payload.Error)
	}

	// Extract p[1]
	for _, entry := range payload.Result {
		if len(entry.P) >= 2 {
			f, err := strconv.ParseFloat(entry.P[1], 64)
			if err != nil {
				return 0, fmt.Errorf("invalid float: %w", err)
			}
			return f, nil
		}
	}

	return 0, fmt.Errorf("no p[1] value available in response")
}

func getBalance(ctx context.Context, publicKey string) (uint64, error) {

	// not a network call, just key parsing
	pub, err := solana.PublicKeyFromBase58(publicKey)
	if err != nil {
		return 0, fmt.Errorf("invalid public key: %w", err)
	}
	//TODO: add semaphore to limit concurrent requests
	out, err := client.GetBalance(
		ctx,
		pub,
		rpc.CommitmentFinalized,
	)
	if err != nil {
		return 0, fmt.Errorf("rpc error: %w", err)
	}

	return out.Value, nil
}

func handleBalance(c *gin.Context) {
	var req BalanceRequest

	// parse request body
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid request"})
		return
	}

	// apply timeout to prevent client hanging RPC requests
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()

	balance, err := getBalance(ctx, req.PublicKey)
	if err != nil {
		log.Println("GetBalance error:", err)

		// error because of timeout
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			c.JSON(http.StatusGatewayTimeout, ErrorResponse{Error: "request timed out"})
			return
		}

		// other errors
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to get balance"})
		return
	}
	// get exchange rate for conversion
	rate, err := getExchangeRate(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusBadGateway, ErrorResponse{Error: "failed to get exchange rate for lamports to EUR conversion"})
		return
	}
	eurBalance := lamportsToEUR(int64(balance), rate)

	resp := BalanceResponse{
		Balance: eurBalance,
	}

	c.JSON(http.StatusOK, resp)
}
func loadPrivateKey(b58 string) (solana.PrivateKey, error) {
	raw, err := base58.Decode(b58)
	if err != nil {
		return nil, fmt.Errorf("invalid base58: %w", err)
	}

	switch len(raw) {
	case 64:
		// Already a valid Solana keypair
		return solana.PrivateKey(raw), nil

	case 32:
		// Seed only — expand to full keypair
		full := ed25519.NewKeyFromSeed(raw)
		return solana.PrivateKey(full), nil

	default:
		return nil, fmt.Errorf("unsupported key length %d bytes (must be 32 or 64)", len(raw))
	}
}

func eurToSol(eurStr string, rate float64) (uint64, error) {

	trim := strings.TrimSpace(strings.TrimPrefix(eurStr, "EUR"))
	f, err := strconv.ParseFloat(trim, 64)
	if err != nil {
		return 0, err
	}
	sol := f / rate
	lamports := uint64(sol * 1e9)
	if lamports <= 0 {
		return 0, errors.New("amount too small")
	}
	return lamports, nil
}

func lamportsToEUR(lamports int64, rate float64) string {
	if rate < 0 {
		sol := float64(lamports) / 1e9
		eur := sol * -rate
		return "EUR - " + strconv.FormatFloat(eur, 'f', 2, 64)
	}
	sol := float64(lamports) / 1e9
	eur := sol * rate
	return "EUR " + strconv.FormatFloat(eur, 'f', 2, 64)
}
