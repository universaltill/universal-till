package data

// LocationsAddressEnabledKey is the settings-table key holding whether the
// Locations page records an optional street address per location
// (ut-docs#7469, toggle ut-docs#7639). Exactly "true" = on; absent or any
// other value = off. Shop-wide: written through saveShopSettings.
const LocationsAddressEnabledKey = "locations.address_enabled"
