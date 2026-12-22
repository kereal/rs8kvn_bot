// Guards list screens against out-of-order responses: a slow request started
// under filter A must not overwrite the items rendered for a newer filter B.
//
// Usage:
//   const guard = createLatestGuard()
//   async function load() {
//     const isCurrent = guard.begin()
//     try {
//       const data = await api.get(url)
//       if (!isCurrent()) return   // an older response lost the race
//       items = data.items
//     } catch (err) {
//       if (!isCurrent()) return
//       items = []               // never keep rows from another filter
//       error = humanError(err)
//     }
//   }
export function createLatestGuard() {
  let current = 0

  return {
    // Starts a new request and returns a predicate telling whether its result
    // is still the newest.
    begin() {
      current += 1
      const id = current
      return () => id === current
    },
    // Invalidates every in-flight request (used on unmount or hard reset).
    cancel() {
      current += 1
    },
    get pending() {
      return current
    }
  }
}
