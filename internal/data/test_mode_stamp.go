package data

// testShopKey is the per-till entitlement setting cloudsync caches
// (entitlement.KeyTestShop; data must not import entitlement). Only "true"
// means a test shop (entitlement.TestShop's rule).
const testShopKey = "entitlement.test_shop"

// testModeStampSQL stamps a row from the cached flag: 1 for exactly "true",
// 0 for no row or any other value. One expression, one bind (testShopKey).
// Evaluated inside the same INSERT, so the stamp is atomic with the row and
// needs no network or separate read that could fail the sale (ut-docs#8080,
// ADR-0204).
const testModeStampSQL = `COALESCE((SELECT 1 FROM settings WHERE key = ? AND value = 'true'), 0)`
