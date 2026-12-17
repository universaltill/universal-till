// On-screen keyboard layouts for osk.js (owner 2026-12-16: "change language
// option on the keyboard, they can type in different languages"). DATA ONLY:
// everything after the `=` below is strict JSON (web/osk_layouts_test.go
// parses it and checks every layout is complete), so a new language is a new
// entry here, never new code in osk.js. Loaded right before osk.js
// (base.html, defer keeps the order).
//
// Shape:
//   order    the globe menu's order
//   aliases  UI locale -> layout it defaults to when it has none of its own
//            (ms types plain Latin)
//   symbols  the shared ?123 layer (4 rows; osk.js adds the bottom row)
//   layouts  id -> {
//     name     the language's own name (shown in the menu and on Space)
//     short    2-3 letters on the globe key
//     locale   BCP-47 tag used for upper-casing (tr: i -> İ, de: ß -> SS)
//     dir      ltr | rtl (rtl sets dir="auto" on the field being typed in)
//     letters  4 rows: digits, then 3 letter rows (⇧ and ⌫ in the last)
//     shift    "upper" (upper-case the letters layer) or 4 rows of its own
//     punct    the two keys either side of Space
//     longpress  key -> accented/extra characters offered on a long press
//     labels   key -> what the key shows when the character is invisible
//   }
// Chinese (zh_Hans) has no layout yet: pinyin needs an input method, which is
// a separate card. A zh till keeps the device's own keyboard where there is
// one, and the globe offers the Latin layouts.
window.UT_OSK_LAYOUTS = {
  "order": ["en", "de", "fr", "es", "pt", "it", "tr", "el", "ru", "ar", "fa"],
  "aliases": { "ms": "en" },
  "symbols": [
    ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
    ["@", "#", "£", "$", "€", "%", "&", "*", "(", ")"],
    ["-", "_", "+", "=", "/", ":", ";", "\"", "'"],
    ["!", "¡", "?", "¿", "~", "<", ">", "[", "]", "⌫"]
  ],
  "layouts": {
    "en": {
      "name": "English", "short": "EN", "locale": "en", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["q", "w", "e", "r", "t", "y", "u", "i", "o", "p"],
        ["a", "s", "d", "f", "g", "h", "j", "k", "l"],
        ["⇧", "z", "x", "c", "v", "b", "n", "m", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "a": ["à", "á", "â", "ä", "ã", "å"], "e": ["è", "é", "ê", "ë"],
        "i": ["ì", "í", "î", "ï"], "o": ["ò", "ó", "ô", "ö", "õ"],
        "u": ["ù", "ú", "û", "ü"], "c": ["ç"], "n": ["ñ"]
      }
    },
    "de": {
      "name": "Deutsch", "short": "DE", "locale": "de", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["q", "w", "e", "r", "t", "z", "u", "i", "o", "p", "ü"],
        ["a", "s", "d", "f", "g", "h", "j", "k", "l", "ö", "ä"],
        ["⇧", "y", "x", "c", "v", "b", "n", "m", "ß", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "a": ["ä", "à", "á"], "o": ["ö", "ó", "ò"], "u": ["ü", "ú", "ù"],
        "e": ["é", "è", "ê"], "s": ["ß"]
      }
    },
    "fr": {
      "name": "Français", "short": "FR", "locale": "fr", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["a", "z", "e", "r", "t", "y", "u", "i", "o", "p", "é", "è"],
        ["q", "s", "d", "f", "g", "h", "j", "k", "l", "m", "à", "ç"],
        ["⇧", "w", "x", "c", "v", "b", "n", "'", "ù", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "e": ["é", "è", "ê", "ë"], "a": ["à", "â", "æ"], "c": ["ç"],
        "i": ["î", "ï"], "o": ["ô", "œ"], "u": ["ù", "û", "ü"], "y": ["ÿ"]
      }
    },
    "es": {
      "name": "Español", "short": "ES", "locale": "es", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["q", "w", "e", "r", "t", "y", "u", "i", "o", "p", "á", "é", "ü"],
        ["a", "s", "d", "f", "g", "h", "j", "k", "l", "ñ", "í"],
        ["⇧", "z", "x", "c", "v", "b", "n", "m", "ó", "ú", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "a": ["á"], "e": ["é"], "i": ["í"], "o": ["ó"], "u": ["ú", "ü"], "n": ["ñ"]
      }
    },
    "pt": {
      "name": "Português", "short": "PT", "locale": "pt", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["q", "w", "e", "r", "t", "y", "u", "i", "o", "p", "á", "é", "ó"],
        ["a", "s", "d", "f", "g", "h", "j", "k", "l", "ç", "ã"],
        ["⇧", "z", "x", "c", "v", "b", "n", "m", "õ", "ê", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "a": ["á", "à", "â", "ã", "ª"], "e": ["é", "ê", "è"], "i": ["í"],
        "o": ["ó", "ô", "õ", "º"], "u": ["ú", "ü"], "c": ["ç"]
      }
    },
    "it": {
      "name": "Italiano", "short": "IT", "locale": "it", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["q", "w", "e", "r", "t", "y", "u", "i", "o", "p", "è", "é"],
        ["a", "s", "d", "f", "g", "h", "j", "k", "l", "ò", "à"],
        ["⇧", "z", "x", "c", "v", "b", "n", "m", "ù", "ì", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "a": ["à", "á"], "e": ["è", "é"], "i": ["ì", "í"], "o": ["ò", "ó"], "u": ["ù", "ú"]
      }
    },
    "tr": {
      "name": "Türkçe", "short": "TR", "locale": "tr", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["q", "w", "e", "r", "t", "y", "u", "ı", "o", "p", "ğ", "ü"],
        ["a", "s", "d", "f", "g", "h", "j", "k", "l", "ş", "i"],
        ["⇧", "z", "x", "c", "v", "b", "n", "m", "ö", "ç", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "a": ["â"], "i": ["î"], "u": ["û"], "g": ["ğ"], "s": ["ş"], "c": ["ç"], "o": ["ö"]
      }
    },
    "el": {
      "name": "Ελληνικά", "short": "ΕΛ", "locale": "el", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["ς", "ε", "ρ", "τ", "υ", "θ", "ι", "ο", "π", "έ", "ί", "ό"],
        ["α", "σ", "δ", "φ", "γ", "η", "ξ", "κ", "λ", "ά", "ή"],
        ["⇧", "ζ", "χ", "ψ", "ω", "β", "ν", "μ", "ύ", "ώ", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": {
        "ι": ["ί", "ϊ", "ΐ"], "υ": ["ύ", "ϋ", "ΰ"], "ε": ["έ"], "ο": ["ό"],
        "α": ["ά"], "η": ["ή"], "ω": ["ώ"], "σ": ["ς"]
      }
    },
    "ru": {
      "name": "Русский", "short": "RU", "locale": "ru", "dir": "ltr",
      "letters": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["й", "ц", "у", "к", "е", "н", "г", "ш", "щ", "з", "х", "ъ"],
        ["ф", "ы", "в", "а", "п", "р", "о", "л", "д", "ж", "э"],
        ["⇧", "я", "ч", "с", "м", "и", "т", "ь", "б", "ю", "⌫"]
      ],
      "shift": "upper",
      "punct": [",", "."],
      "longpress": { "е": ["ё"], "ь": ["ъ"] }
    },
    "ar": {
      "name": "العربية", "short": "ع", "locale": "ar", "dir": "rtl",
      "letters": [
        ["١", "٢", "٣", "٤", "٥", "٦", "٧", "٨", "٩", "٠"],
        ["ض", "ص", "ث", "ق", "ف", "غ", "ع", "ه", "خ", "ح", "ج", "د"],
        ["ش", "س", "ي", "ب", "ل", "ا", "ت", "ن", "م", "ك", "ط"],
        ["⇧", "ئ", "ء", "ؤ", "ر", "لا", "ى", "ة", "و", "ز", "ظ", "⌫"]
      ],
      "shift": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["َ", "ً", "ُ", "ٌ", "ِ", "ٍ", "ْ", "ّ", "إ", "أ", "آ", "ذ"],
        ["لإ", "لأ", "لآ", "؛", "؟", "«", "»", "(", ")", "-", "ـ"],
        ["⇧", "٪", "!", ":", "/", "\"", "'", "~", "÷", "×", "⌫"]
      ],
      "punct": ["،", "."],
      "longpress": {
        "ا": ["أ", "إ", "آ"], "ي": ["ى", "ئ"], "و": ["ؤ"], "ه": ["ة"]
      }
    },
    "fa": {
      "name": "فارسی", "short": "فا", "locale": "fa", "dir": "rtl",
      "letters": [
        ["۱", "۲", "۳", "۴", "۵", "۶", "۷", "۸", "۹", "۰"],
        ["ض", "ص", "ث", "ق", "ف", "غ", "ع", "ه", "خ", "ح", "ج", "چ"],
        ["ش", "س", "ی", "ب", "ل", "ا", "ت", "ن", "م", "ک", "گ"],
        ["⇧", "ظ", "ط", "ز", "ر", "ذ", "د", "پ", "و", "‌", "⌫"]
      ],
      "shift": [
        ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"],
        ["ً", "ٌ", "ٍ", "َ", "ُ", "ِ", "ّ", "ْ", "آ", "ء", "أ", "إ"],
        ["ؤ", "ئ", "ي", "ة", "ك", "ژ", "«", "»", "؛", "؟", "ـ"],
        ["⇧", "ٔ", "٪", "!", ":", "/", "(", ")", "‌", "⌫"]
      ],
      "punct": ["،", "."],
      "longpress": {
        "ا": ["آ", "أ", "إ"], "ی": ["ئ", "ي"], "و": ["ؤ"], "ه": ["ۀ", "ة"], "ز": ["ژ"], "ک": ["ك"]
      },
      "labels": { "‌": "نیم‌فاصله" }
    }
  }
};
