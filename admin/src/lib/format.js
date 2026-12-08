const GIB = 1024 ** 3

export function bytesToGib(bytes) {
  if (!bytes) return 0
  return Math.round((bytes / GIB) * 100) / 100
}

export function gibToBytes(gib) {
  const value = Number(gib)
  if (!Number.isFinite(value) || value <= 0) return 0
  return Math.round(value * GIB)
}

export function formatGib(bytes) {
  if (!bytes || bytes <= 0) return '∞'
  return `${bytesToGib(bytes)} ГБ`
}

// "Updated at HH:MM" next to the refresh button on list screens.
export function formatTime(value) {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'
  return new Intl.DateTimeFormat('ru-RU', { hour: '2-digit', minute: '2-digit' }).format(date)
}

export function formatDate(value) {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '—'
  return new Intl.DateTimeFormat('ru-RU', {
    day: '2-digit',
    month: '2-digit',
    year: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  }).format(date)
}

// Minor units: RUB — kopecks (1 RUB = 100), XTR — whole Stars (1 Star = 1 minor
// unit). Never mix currencies in one aggregate.
function isStars(currency) {
  return String(currency || 'RUB').toUpperCase() === 'XTR'
}

// User input → API minor units. RUB: major units × 100 (rounded); XTR: whole
// Stars, no scaling — the Star IS the minor unit.
export function toMinorUnits(value, currency = 'RUB') {
  const major = Number(value)
  if (!Number.isFinite(major) || major <= 0) return 0
  return isStars(currency) ? Math.round(major) : Math.round(major * 100)
}

// API minor units → user input value (inverse of toMinorUnits).
export function fromMinorUnits(minor, currency = 'RUB') {
  const value = Number(minor)
  if (!Number.isFinite(value) || value <= 0) return 0
  return isStars(currency) ? value : value / 100
}

// Currency registry the panel can render. Anything else falls back to a plain
// "value CODE" label instead of throwing: one unknown code must never take a
// whole screen down (Intl.NumberFormat throws RangeError on "ABC").
export const KNOWN_CURRENCIES = ['RUB', 'USD', 'EUR', 'XTR']

export function normalizeCurrency(currency) {
  return String(currency || '').trim().toUpperCase()
}

// The API never sends formatted strings.
export function formatMoney(minor, currency = 'RUB') {
  if (minor === null || minor === undefined) return '—'

  const code = normalizeCurrency(currency) || 'RUB'
  const value = Number(minor)

  if (code === 'XTR') {
    if (!Number.isFinite(value)) return '—'
    // Intl has no XTR currency formatting — label whole Stars by hand.
    return `${new Intl.NumberFormat('ru-RU').format(value)} Stars`
  }

  if (!Number.isFinite(value)) return '—'

  if (!KNOWN_CURRENCIES.includes(code)) {
    return `${new Intl.NumberFormat('ru-RU').format(value / 100)} ${code}`
  }

  return new Intl.NumberFormat('ru-RU', {
    style: 'currency',
    currency: code,
    maximumFractionDigits: (value / 100) % 1 === 0 ? 0 : 2
  }).format(value / 100)
}

// Durations are stored in days. Russian plural forms: 1 день, 2 дня, 5 дней.
export function formatDays(days) {
  const n = Math.abs(Number(days) || 0)
  const mod10 = n % 10
  const mod100 = n % 100
  let word = 'дней'
  if (mod10 === 1 && mod100 !== 11) word = 'день'
  else if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) word = 'дня'
  return `${n} ${word}`
}

export const errorMessages = {
  unauthorized: 'Токен неверный или истёк',
  bad_request: 'Некорректные данные',
  unsupported_media_type: 'Формат запроса не JSON — сервер отклонил его',
  validation: 'Проверьте поля формы — сервер отклонил значения',
  conflict: 'Конфликт состояния — обновите список',
  rate_limited: 'Слишком много попыток — подождите минуту',
  not_found: 'Запись не найдена',
  name_taken: 'Такая запись уже существует',
  protected: 'Эту запись нельзя изменить или удалить',
  in_use: 'Запись используется — сначала уберите зависимости',
  stale: 'Состояние уже изменилось — обновите список',
  internal: 'Внутренняя ошибка сервера',
  network: 'Бот недоступен — проверьте, что он запущен и адрес ADMIN_LISTEN верный'
}

// The Russian text from details (when the server sends it) beats the generic
// code description: the operator needs the concrete refusal, not a category
// label. A raw message is never shown — it is English and technical.
export function humanError(err) {
  const details = err?.details
  if (details && typeof details === 'object') {
    const text = details.message || details.reason
    if (typeof text === 'string' && text.trim()) return text
  }
  return errorMessages[err?.code] || 'Неизвестная ошибка'
}
