

# Caching transaction details
A map was used to cache transactions. Each pubkey/account would have a list of corresponding transactions. After every successful transaction : the cache would be updated so when the /transaction endpoint was triggered for a certain pubkey it would just fetch the ones that were not there, specifically the ones from before the latest transaction within the cache which would also then get cached as well. This allowed for transactions to be retrieved quickly. 

An issue that arose was because fetching transactions concurrently leads to the rpc being rate-limited, transactions would not be fetched and this would lead to the cache being not updated properly. Changing the rpc client and decreasing thread count seemed to have worked but this  would increase the time to fetch transactions.
