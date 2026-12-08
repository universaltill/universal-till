// Static max_length check (ut-docs#4475). en.meta.json gives some keys a
// `max_length` (code points, the same unit bundle_checks.check_string in
// ut-translations counts with Python len()). overLimit returns the strings of
// one locale that exceed it. Pure: no files, no till.
'use strict';

// overLimit(locale, strings, meta) -> [{ locale, key, length, limit }]
// Only keys with max_length > 0 that are present and a non-empty string in
// `strings` are checked; findings keep the order of `strings`.
function overLimit(locale, strings, meta) {
  const out = [];
  for (const [key, value] of Object.entries(strings || {})) {
    const limit = meta && meta[key] && meta[key].max_length;
    if (!(limit > 0) || typeof value !== 'string' || value === '') continue;
    const length = [...value].length;
    if (length > limit) out.push({ locale, key, length, limit });
  }
  return out;
}

module.exports = { overLimit };
