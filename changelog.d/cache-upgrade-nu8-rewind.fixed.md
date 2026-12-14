Upgrading an unversioned pre-PQ block cache on Mainnet or Testnet now keeps
cached blocks below the ZIP 280 NU8 activation height (`3,685,000` on Mainnet,
`4,726,000` on Testnet) instead of wiping and rebuilding from genesis. Pre-NU8
Mainnet caches upgrade in place, and post-NU8 caches rewind only to the NU8
activation height before writing the cache format version file.
