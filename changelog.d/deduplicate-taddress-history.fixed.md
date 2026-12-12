`GetTaddressTransactions` and `GetTaddressTxids` now return each matching
transaction once in first-seen order when the backend lists duplicate txids,
and fail with gRPC `Internal` on malformed txid replies.
