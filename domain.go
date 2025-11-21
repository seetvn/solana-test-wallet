package main

import "time"

type InitResponse struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
}

type ExchangeRateResponse struct {
	SolEur float64 `json:"sol_eur"`
	Error  string  `json:"error,omitempty"`
}

type BalanceRequest struct {
	PublicKey string `json:"public_key"`
}

type BalanceResponse struct {
	Balance string `json:"balance"`
}

type SendRequest struct {
	PrivateKey string `json:"private_key"`
	To         string `json:"to"`
	Amount     string `json:"amount"`
}

type SendResponse struct {
	Signature string `json:"signature"`
}

type TransactionsRequest struct {
	PublicKey string `json:"public_key"`
}

type TransactionsResponse struct {
	Transactions []*Transaction `json:"transactions"`
}

type Transaction struct {
	Created      time.Time `json:"created"`
	Amount       string    `json:"amount"`
	Counterparty string    `json:"counterparty"`
	Signature    string    `json:"signature"`
}

type ErrorResponse struct {
	Error string `json:"error"`
}
