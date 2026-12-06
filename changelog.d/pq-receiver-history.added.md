`GetPqReceiverHistory` returns the history of one PQ receiver on the chain
that ends at a given block hash: the transactions that pay it in the range,
then the ones that spend those payments. `GetLightdInfo` reports
`pqReceiverHistorySupport` when the node supports PQ addresses.

- Blocks more than 100 below the end come from the node's address index
  (`getaddresstxids`). The last 100 come from the block cache, checked by
  hash against the requested end. The node's block at the boundary must
  match before and after the index read.
- Spends of coins created before the range are left out.
- A request whose end block, boundary block or transactions are no longer
  on the node's chain gets `Aborted`, and the client retries at a new tip.
