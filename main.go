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
	"sync"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/gagliardetto/solana-go/rpc/ws"

	confirm "github.com/gagliardetto/solana-go/rpc/sendAndConfirmTransaction"
	"github.com/gin-gonic/gin"
	"github.com/mr-tron/base58"
)

var client = rpc.New(rpc.DevNet_RPC)

var exchangeRateCache float64

// concurrency primitives
var exchangeRateMutex = &sync.RWMutex{}

var accountLocks sync.Map            // map[string]*sync.Mutex to lock per account for transaction caching
var accountTransactionLocks sync.Map // map[string]*sync.Mutex to lock per account for actual transaction sending
var accountTransactions sync.Map     // Changed from: map[string][]*Transaction

func main() {

	// Start background goroutine to refresh exchange rate every 10 seconds.
	// the background goroutine updates and all other other handlers read
	go func() {
		// Initial fetch
		_, _ = getExchangeRate(context.Background())

		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		for range ticker.C {
			_, _ = getExchangeRate(context.Background())
		}
	}()

	r := gin.Default()
	r.POST("/init", handleInit)
	r.POST("/exchange_rate", handleExchangeRate)
	r.POST("/balance", handleBalance)
	r.POST("/send", handleSend)
	r.POST("/transactions", handleTransactions)
	r.Run(":8888")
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

	// 1 - create new wallet
	priv, pub := createWallet()
	resp := InitResponse{
		PublicKey:  pub.String(),
		PrivateKey: priv.String(),
	}
	// 2 - return response
	c.JSON(http.StatusOK, resp)
}

func handleExchangeRate(c *gin.Context) {
	// 1 - get exchange rate
	// - - critical region : acquire read lock  - -
	exchangeRateMutex.RLock()
	rate := exchangeRateCache
	if rate == 0 {
		//TODO : handle error better -> refetch?
		exchangeRateMutex.RUnlock()
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "exchange rate not available"})
		return
	}
	exchangeRateMutex.RUnlock()
	// -- end of critical region --

	// 2 - return response
	c.JSON(http.StatusOK, ExchangeRateResponse{SolEur: rate})
}

func getExchangeRate(ctx context.Context) (float64, error) {

	// fetch exchange rate from Kraken API

	fmt.Println(" 🪙🪙fetching exchange rate 🪙🪙")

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
			//  -- critical region : refresh cache --
			exchangeRateMutex.Lock()
			exchangeRateCache = f
			exchangeRateMutex.Unlock()
			// -- end of critical region --
			return f, nil
		}
	}

	return 0, fmt.Errorf("no p[1] value available in response")
}

func getBalance(ctx context.Context, publicKey string) (uint64, error) {

	// not a network call just key parsing
	pub, err := solana.PublicKeyFromBase58(publicKey)
	if err != nil {
		return 0, fmt.Errorf("invalid public key: %w", err)
	}
	//TODO: add rate-limiter to limit concurrent requests
	out, err := client.GetBalance(
		ctx,
		pub,
		rpc.CommitmentConfirmed,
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

	// 1 - get balance in lamports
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
	// 2 - get exchange rate for conversion
	// -- critical region : acquire read lock to get exchange rate --
	exchangeRateMutex.RLock()
	rate := exchangeRateCache
	if rate == 0 {
		exchangeRateMutex.RUnlock()
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "handleBalance : exchange rate not available"})
		return
	}
	exchangeRateMutex.RUnlock()
	// -- end of critical region --

	// 3 - convert lamports to EUR string
	eurBalance := lamportsToEUR(int64(balance), rate)

	// 4 - return response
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

func handleSend(c *gin.Context) {

	// send SOL from one account to another

	var req SendRequest

	// bind JSON request body
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid request"})
		return
	}

	// ---- 0. Load sender private key ----
	privKey, err := loadPrivateKey(req.PrivateKey)

	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid private key"})
		return
	}
	log.Println("Using sender:", privKey.PublicKey().String())

	// ---- 1. Load recipient public key ----
	receiverPub, err := solana.PublicKeyFromBase58(req.To)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid recipient public key"})
		return
	}

	// ---- 2. Convert EUR to SOL ----
	// -- critical region : acquire read lock to get exchange rate --
	exchangeRateMutex.RLock()
	rate := exchangeRateCache
	if rate == 0 {
		exchangeRateMutex.RUnlock()
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "handleSend : exchange rate not available"})
		return
	}
	exchangeRateMutex.RUnlock()
	// -- end of critical region --

	convertedSols, err := eurToSol(req.Amount, rate) //changes EUR string to lamports
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "failed to convert"})
		return
	}

	ctx := c.Request.Context()
	// ---- 2.5 Check sender balance ----

	senderBalance, err := getBalance(ctx, privKey.PublicKey().String())
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to check sender balance"})
		return
	}

	if senderBalance < convertedSols {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "insufficient funds"})
		return
	}

	// ============================
	// 3. BUILD TRANSACTION
	// ============================

	// 3.1 - get latest blockhash (Solana refuses old blockhashes)

	// -- critical region : acquire transaction lock for this sender --
	// to ensure that only one transaction per sender is built/sent at a time
	// and not spam the network with multiple requests
	txSolanaLock := getTransactionLockForPub(privKey.PublicKey().String())
	txSolanaLock.Lock()
	defer txSolanaLock.Unlock()

	// Create independent context for Solana operations that won't be cancelled by HTTP
	solanaCTX, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	bh, err := client.GetLatestBlockhash(solanaCTX, rpc.CommitmentConfirmed)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to get blockhash"})
		return
	}

	// 3.2 - create transfer in'struct'ion
	// hahah get it? cos structs??
	// please laugh
	transferTx, err := solana.NewTransaction(
		[]solana.Instruction{
			system.NewTransferInstruction(
				convertedSols,       // lamports (1 SOL = 1,000,000,000 lamports)
				privKey.PublicKey(), // sender
				receiverPub,         // receiver
			).Build(),
		},
		bh.Value.Blockhash,
		solana.TransactionPayer(privKey.PublicKey()),
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to create transaction"})
		return
	}
	log.Println("Transaction built")

	// ============================
	// 4. SIGN TRANSACTION
	// ============================

	_, err = transferTx.Sign(func(pub solana.PublicKey) *solana.PrivateKey {
		// match signer to required accounts
		if pub.Equals(privKey.PublicKey()) {
			return &privKey
		}
		return nil
	})

	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to sign transaction"})
		return
	}
	log.Println("Transaction signed")

	// ============================
	// 5. SEND + CONFIRM ONCHAIN
	// ============================

	// TODO: persistent websocket connection instead of creating new one each request
	// ============================
	// 5. SEND + CONFIRM ONCHAIN
	// ============================

	// 5.1 - connect to websocket
	wsClient, err := ws.Connect(solanaCTX, rpc.DevNet_WS)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to connect websocket"})
		return
	}
	defer wsClient.Close()

	// 5.2 - send with options
	opts := rpc.TransactionOpts{
		SkipPreflight:       true,                    // Skip simulation
		PreflightCommitment: rpc.CommitmentConfirmed, // Use latest state for preflight (even though we skip it)
	}

	timeout := 30 * time.Second

	sig, err := confirm.SendAndConfirmTransactionWithOpts(
		solanaCTX,
		client,
		wsClient,
		transferTx,
		opts,
		&timeout,
	)

	if err != nil {
		log.Println("SendAndConfirmTransaction error:", err)
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "transaction failed"})
		return
	}

	log.Println("Transaction confirmed with signature:", sig.String())
	// save transaction to in-memory list - "cache"
	// transactions = append(transactions, &Transaction{
	// 	Created:      time.Now(),
	// 	Amount:       strconv.FormatUint(convertedSols, 10),
	// 	Counterparty: receiverPub.String(),
	// 	Signature:    sig.String(),
	// })

	// save sender-specific transactions
	insertTransactionSorted(privKey.PublicKey().String(), &Transaction{
		Created:      time.Now(),
		Amount:       strconv.FormatInt(-int64(convertedSols), 10), //ngeated
		Counterparty: receiverPub.String(),
		Signature:    sig.String(),
	})
	// save receiver-specific transactions
	insertTransactionSorted(receiverPub.String(), &Transaction{
		Created:      time.Now(),
		Amount:       strconv.FormatUint(convertedSols, 10),
		Counterparty: privKey.PublicKey().String(),
		Signature:    sig.String(),
	})

	// ============================
	// 6. RETURN SUCCESS RESPONSE
	// ============================

	var resp SendResponse
	resp.Signature = sig.String()
	c.JSON(http.StatusOK, resp)
}

func handleTransactions(c *gin.Context) {

	// list all transactions for a given account

	// json binding
	var req TransactionsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Error: "invalid request"})
		return
	}

	reqPublicKey := req.PublicKey

	//  1  - check for cahched transactions first
	trans, exists := accountTransactions.Load(reqPublicKey)

	transactionsForAccount, _ := trans.([]*Transaction)
	var allSignatures []*rpc.TransactionSignature
	var err error

	// 1.1 - not exists in cache, fetch from network
	if !exists {
		log.Println(" 😱😱 No cached signatures, fetching all signatures from network 😱😱")
		// fetch all signatures for the account
		allSignatures, err = fetchSignatures(c.Request.Context(), solana.MustPublicKeyFromBase58(reqPublicKey))
		if err != nil {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch all signatures from network"})
			return
		}

		// 1.1 - exists in cache, fetch only missing signatures
	} else {

		log.Println(" 🖋️🖋️ Using cached signatures : will only fetching mising ones 🖋️🖋️ ")

		// get timestamp of  earliest cached transaction
		// guaranteed there is at least one transaction
		mostRecent := transactionsForAccount[len(transactionsForAccount)-1].Signature
		sig, err := solana.SignatureFromBase58(mostRecent)
		if err != nil {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Error: " failed fetching transaction : failed to parse cached signature"})
			return
		}

		// fetch all signatures before that signature sincesce latest ones are in cache
		allSignatures, err = fetchSignaturesBefore(c.Request.Context(), solana.MustPublicKeyFromBase58(reqPublicKey), sig)
		if err != nil {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch signatures from network"})
			return
		}
	}

	// 2 - fetch transaction details for each signature
	log.Println(" 🤓 🤓 Fetching transaction details for", len(allSignatures), "signatures 🤓 🤓 ")

	// no new signatures -> so just return cached transactions
	if len(allSignatures) == 0 {
		latestTransaction := transactionsForAccount[0]
		exchangeRateMutex.RLock()

		// convert latest transaction amount to EUR
		if v, err := strconv.ParseInt(latestTransaction.Amount, 10, 64); err == nil {
			latestTransaction.Amount = lamportsToEUR(v, exchangeRateCache)
		}

		exchangeRateMutex.RUnlock()

		transactionsForAccount[0] = latestTransaction

		c.JSON(http.StatusOK, TransactionsResponse{Transactions: transactionsForAccount})
		return
	}

	// NOTE : if there is an error in fetching transactions, the cahce gets updated wrong
	// from that point onwards cache updates are wrong
	// quick fix : restart server and running endpint works
	fetchedTransactions, err := fetchTransactionDetails(c.Request.Context(), solana.MustPublicKeyFromBase58(reqPublicKey), allSignatures)
	log.Println(" 🤓 🤓 Fetched", len(fetchedTransactions), "transactions 🤓 🤓 ")
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Error: "failed to fetch transaction details from network"})
		return
	}

	// 3 - merge fetched transactions into cache
	{
		// - - critical section: acquire lock for this account to update its transactions --
		lock := getLockForPub(reqPublicKey)
		lock.Lock()
		defer lock.Unlock() // defer here because operation scope is larger

		if !exists {
			accountTransactions.Store(reqPublicKey, fetchedTransactions)
		} else {
			existingTxs := trans.([]*Transaction)
			//  - - - critical region : convert cached lamport amounts to EUR - - -
			exchangeRateMutex.RLock()
			rate := exchangeRateCache
			exchangeRateMutex.RUnlock()
			// - - end of critical region --

			// convert existing cached amounts to EUR strings
			for i, t := range existingTxs {
				if v, err := strconv.ParseInt(t.Amount, 10, 64); err == nil {
					existingTxs[i].Amount = lamportsToEUR(v, rate)
				}
			}

			// append new transactions to existing cache
			// already sorted since signatures were fetched
			// in chronological order i.e. newest first
			updatedTxs := append(existingTxs, fetchedTransactions...)
			accountTransactions.Store(reqPublicKey, updatedTxs)
		}
	}
	// -- end of critical section --

	//TODO: when there is a mismatch between signatures and transactions fetched -> caching becomes inconsistent
	// Load the transactions from sync.Map
	value, _ := accountTransactions.Load(reqPublicKey)
	txs := value.([]*Transaction)

	log.Println(" ✅ ✅ Cached transactions for account", reqPublicKey, ": now has", len(txs), "transactions ✅ ✅ ")

	// 4 - return all transactions
	c.JSON(http.StatusOK, TransactionsResponse{Transactions: txs})
}

func fetchSignatures(ctx context.Context, pub solana.PublicKey) ([]*rpc.TransactionSignature, error) {

	// fetch all signatures for the given public key, paging as needed

	var all []*rpc.TransactionSignature
	var before *solana.Signature

	limit := 1000

	for {
		opts := &rpc.GetSignaturesForAddressOpts{
			Limit:      &limit,
			Commitment: rpc.CommitmentConfirmed,
		}

		if before != nil {
			opts.Before = *before
		}

		list, err := client.GetSignaturesForAddressWithOpts(ctx, pub, opts)
		if err != nil {
			return nil, err
		}

		if len(list) == 0 {
			break
		}

		all = append(all, list...)

		last := list[len(list)-1].Signature
		before = &last

		// No more pages
		if len(list) < limit {
			break
		}
	}

	return all, nil
}

func fetchSignaturesBefore(ctx context.Context, pub solana.PublicKey, beforeSig solana.Signature) ([]*rpc.TransactionSignature, error) {

	// fetch all signatures for the given public key before the given signature, paging as needed

	var result []*rpc.TransactionSignature
	// Start from the given signature
	var before *solana.Signature = &beforeSig
	limit := 1000

	for {
		opts := &rpc.GetSignaturesForAddressOpts{
			Limit:      &limit,
			Before:     *before,
			Commitment: rpc.CommitmentConfirmed,
		}

		sigs, err := client.GetSignaturesForAddressWithOpts(ctx, pub, opts)
		if err != nil {
			return nil, err
		}
		if len(sigs) == 0 {
			break
		}

		// Add all signatures from this batch
		result = append(result, sigs...)

		// Stop paging if fewer than limit returned (reached the end)
		if len(sigs) < limit {
			break
		}

		// Prepare next page
		last := sigs[len(sigs)-1].Signature
		before = &last
	}

	return result, nil
}

func fetchTransactionDetails(ctx context.Context, pub solana.PublicKey, sigs []*rpc.TransactionSignature) ([]*Transaction, error) {

	// fetch transaction details for each signature concurrently

	// Pre-allocate result slice to preserve order
	results := make([]*Transaction, len(sigs))
	// local mutex to protect writes to results slice
	// var mu sync.Mutex

	// TODO: use different RPC endpoint for history fetching - this one fails after some requests
	// TODO: add retry logic for rate-limit errors
	historyClient := rpc.New("https://solana-devnet.g.alchemy.com/v2/demo")

	// Semaphore to control concurrency (max 10 goroutines at once)
	const maxConcurrent = 10 // incrase if needed.
	sem := make(chan struct{}, maxConcurrent)

	// WaitGroup to wait for all goroutines to complete
	var wg sync.WaitGroup

	// Loop through all signatures with index
	for i, s := range sigs {
		wg.Add(1)         // Increment counter for this goroutine
		sem <- struct{}{} // Acquire semaphore slot (blocks if 10 are running)

		// Launch goroutine for this signature
		go func(idx int, sig *rpc.TransactionSignature) {
			defer wg.Done()          // Decrement counter when done
			defer func() { <-sem }() // Release semaphore slot

			// Fetch transaction
			tx, err := historyClient.GetTransaction(ctx, sig.Signature, &rpc.GetTransactionOpts{
				Commitment: rpc.CommitmentConfirmed,
			})
			if err != nil {
				// Skip if transaction not retrievable (leave nil)
				fmt.Println(" Skipping transaction fetch error for sig ", sig.Signature.String(), ": ", err)
				return
			}

			// Convert to local model
			parsed, err := convertToLocalModel(pub, sig, tx)
			if err != nil {
				fmt.Println(" Skipping transaction parse error for sig ", sig.Signature.String(), ": ", err)
				return
			}

			// Store at original index to preserve order (protected by mutex)
			// mu.Lock() - not needed since each goroutine writes to unique index
			results[idx] = parsed
			// mu.Unlock()
		}(i, s) // Pass index and signature to goroutine
	}

	// Wait for all goroutines to finish
	wg.Wait()

	// Filter out nils (failed fetches) while preserving order - CLAUDE
	filtered := make([]*Transaction, 0, len(results))
	for _, r := range results {
		if r != nil {
			filtered = append(filtered, r)
		} else {
			log.Println(" Skipped a transaction due to fetch/parse error ", r)
		}
	}

	return filtered, nil
}

func convertToLocalModel(pub solana.PublicKey, sig *rpc.TransactionSignature, tx *rpc.GetTransactionResult) (*Transaction, error) {

	// Basic sanity check
	if tx == nil || tx.Meta == nil {
		return nil, fmt.Errorf("missing transaction meta")
	}

	// Decode the actual solana.Transaction from the envelope
	rawTx, err := tx.Transaction.GetTransaction()
	if err != nil {
		return nil, fmt.Errorf("failed to decode transaction: %w", err)
	}

	pre := tx.Meta.PreBalances
	post := tx.Meta.PostBalances

	if len(pre) != len(post) || len(pre) != len(rawTx.Message.AccountKeys) {
		return nil, fmt.Errorf("mismatched lengths in balances/account keys")
	}

	var amount int64
	var counterparty string

	// Find our account index and compute balance delta
	for i := range pre {
		if pre[i] == post[i] {
			continue
		}

		accKey := rawTx.Message.AccountKeys[i]

		// If this is the pubkey, record the signed change
		if accKey.Equals(pub) {
			diff := int64(post[i]) - int64(pre[i]) // + = received, - = sent
			amount = diff
		} else {
			// Likely counterparty (for a simple SOL transfer)
			// You may want extra checks to skip program/system accounts - GPT-5
			if counterparty == "" {
				counterparty = accKey.String()
			}
		}
	}

	// Derive timestamp: prefer tx.BlockTime, then sig.BlockTime, fallback to now.
	var created time.Time
	switch {
	case tx.BlockTime != nil:
		created = time.Unix(int64(*tx.BlockTime), 0).UTC()
	case sig.BlockTime != nil:
		created = time.Unix(int64(*sig.BlockTime), 0).UTC()
	default:
		created = time.Now().UTC()
	}
	// -- critical region : acquire read lock to get exchange rate --
	exchangeRateMutex.RLock()
	currentRate := exchangeRateCache
	if currentRate == 0 {
		exchangeRateMutex.RUnlock()
		return nil, fmt.Errorf(" converting transaction error : exchange rate not available")
	}
	exchangeRateMutex.RUnlock()
	// -- end of critical region --

	return &Transaction{
		Created: created,
		// convert lamports back to EUR string
		Amount:       lamportsToEUR(amount, currentRate),
		Counterparty: counterparty,
		Signature:    sig.Signature.String(),
	}, nil
}

func getLockForPub(pub string) *sync.Mutex {
	lockIface, _ := accountLocks.LoadOrStore(pub, &sync.Mutex{})
	return lockIface.(*sync.Mutex)
}

func getTransactionLockForPub(pub string) *sync.Mutex {
	lockIface, _ := accountTransactionLocks.LoadOrStore(pub, &sync.Mutex{})
	return lockIface.(*sync.Mutex)
}

func insertTransactionSorted(pub string, tx *Transaction) {
	// insert transaction into account, placing it in correct chronological order (newest first)
	//TODO: make logging more informative

	log.Println(" 📑📑Inserting transaction for account", pub, " 📑 📑")

	// acquire lock for this account to update its transactions
	// -- critical section scope : whole code block needs to be atomic --
	lock := getLockForPub(pub)
	lock.Lock()
	// defer here because operation scope is larger : whole code block needs to be atomic
	defer lock.Unlock()

	// Load current transactions for this account from sync.Map
	value, _ := accountTransactions.LoadOrStore(pub, []*Transaction{})
	accountTxs := value.([]*Transaction)

	if len(accountTxs) == 0 {
		accountTransactions.Store(pub, []*Transaction{tx})
		return
	}

	// find insertion index - finds the first index
	// where accountTxs[i].Created <= tx.Created
	// i.e. the first transaction that is older
	// than or equal to tx
	i := 0
	for i < len(accountTxs) && accountTxs[i].Created.After(tx.Created) {
		i++
	}

	// Create new slice with room for one more transaction
	newTxs := append(accountTxs, nil)
	// Shift elements from original slice to make space at index i
	copy(newTxs[i+1:], accountTxs[i:])
	// Insert new transaction at index i
	newTxs[i] = tx

	// Store the updated slice back to sync.Map
	accountTransactions.Store(pub, newTxs)

	// -- end of critical section --
}
