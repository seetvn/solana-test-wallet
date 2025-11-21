# Sling backend coding challenge

Hello! Welcome to the Sling backend engineering coding challenge.

Your task is to create a server that exposes an API to interract with a
wallet on the Solana DEVNET network. Solana wallets use Solana's native
cryptocurrency, SOL. To make the wallet easier to use, we want to display money
movements in Euros (EUR), not SOL.

## Requirements

This server should implement the following endpoints:

```
// Generates and returns a new keypair
POST /init {} {
  "public_key": "t5LVRrjhJU3g9FegCaL5XzXXcQdX7ZagEFrJ9NnjFeH"
  "private_key": "6Tyktf6mEqUMEKm2ZpLn3srEwk9zsT5jiE54EgPgToikMFYww1LGFUXgwgr6hvc9CikpaNaBH2vmkmqN3Usrxpf"
}

POST /exchange_rate {} {
  "sol_eur": "85.87262"
}

POST /balance{
  "public_key": "t5LVRrjhJU3g9FegCaL5XzXXcQdX7ZagEFrJ9NnjFeH"
} {
  "balance": "EUR 18.11"
}

POST /send {
  "private_key": "6Tyktf6mEqUMEKm2ZpLn3srEwk9zsT5jiE54EgPgToikMFYww1LGFUXgwgr6hvc9CikpaNaBH2vmkmqN3Usrxpf",
  "to": "4zdNGgAtFsW1cQgHqkiWyRsxaAgxrSRRynnuunxzjxu1",
  "amount": "EUR 5.05"
} {
  "signature": "61gr5CoTKS54CnP11DL9kdrLkvwxhiFBYboFnk5f8FPVsVtsquXmBEZH3ZiSq1Y2M3C7a1o7QCm5yJMJTr3Hvt5h"
}

POST /transasctions {
  "public_key": "t5LVRrjhJU3g9FegCaL5XzXXcQdX7ZagEFrJ9NnjFeH"
} {
  // Sorted newest first, oldest last
  "transactions": [
    {
      // Timestamp should be in RFC3339 format
      "created": "2023-09-01T16:01:05Z",
      // Positive amount indicates a credit - i.e. someone has sent us money
      "amount": "EUR 3",
      "counterparty": "4zdNGgAtFsW1cQgHqkiWyRsxaAgxrSRRynnuunxzjxu1",
      "signature": "MJTr3Hvt5h..."
    },
    {
      "created": "2023-09-01T16:00:05Z",
      // Negative amount indicates a debit - i.e. we've sent someone money
      "amount": "EUR -5.05",
      "counterparty": "4zdNGgAtFsW1cQgHqkiWyRsxaAgxrSRRynnuunxzjxu1",
      "signature": "61gr5CoTKS..."
    }
  ]
}
```

- The program should be written in Go, and we've provided some sample code to get you started. The sample code is just a guide - feel free to change the structure if you like.
- The server should listen on port 8888.
- The `send` endpoint should block until the transaction gets to the `confirmed` commitment level.
- All Solana operations that take a commitment level should use `confirmed`. I should be able to `send` a transaction and when that call returns, read it using the `transactions` endpoint.
- The `transactions` endpoint should print all transactions sent and received on the account, converting the amount in SOL to EUR at the current exchange rate.
- The `transactions` endpoint should be able to list >1000 transactions efficiently and quickly.
- The wallet should use the Solana Devnet (Solana's staging environment).
- We run automated tests against the server, so it's important that the endpoint names, input and output objects match the specification above.
- We'll run your code in a Docker container for security. It would be great if you could check your code still runs with the Dockerfile provided by running:

```
docker build -t sling_coding_challenge .
docker run -p 8888:8888 sling_coding_challenge
```

## Pointers

### Questions

If you've got any questions just email us - we're happy to help.

### Time

While this challenge isn't timed, we don't want you to have to spend more than four hours on it. If you're running over this time, please stop and we'll be happy to review what you've written. We'd prefer a submission that's a bit messy but works over one that's well factored/extensively tested etc that doesn't implement the requirements.

### The interview

In the interview, we'll talk through the code you've written. We'll be assessing your understanding of the code and how it runs. With that in mind:

- You can use external libraries, but please understand what they're doing
- You can use AI tools like Cursor or ChatGPT, but please make sure you understand the code they've generated

### Exchange rate

Your code will need to convert SOL to EUR and back. There's a free API for getting the exchange rate at `https://api.kraken.com/0/public/Ticker?pair=SOLEUR`. The response is [documented here](https://docs.kraken.com/rest/#tag/Market-Data/operation/getTickerInformation), but we recommend using the field `p[1]`. For example:

```sh
curl "https://api.kraken.com/0/public/Ticker?pair=SOLEUR" | jq '.result.SOLEUR.p[1]'
"85.87262"
```
