// The QuestParty JSON API client for the family app.
//
// The access token lives only in memory. The refresh token is kept in
// localStorage so a family tablet stays signed in between visits; a native
// app keeps it in the Keychain / Android Keystore instead. On a token_expired
// 401 the client refreshes once and retries; any other 401 signs out.

const REFRESH_KEY = 'chorus.app.refresh_token';
export const DEVICE_NAME = 'QuestParty web app';

let accessToken = null;
let refreshInFlight = null;

export const session = { user: null };

export class ApiError extends Error {
  constructor(status, body) {
    super(body?.message || `HTTP ${status}`);
    this.status = status;
    this.code = body?.code;
    this.fields = body?.fields || {};
  }
}

export function setTokens(t) {
  accessToken = t.access_token;
  session.user = t.user;
  try { localStorage.setItem(REFRESH_KEY, t.refresh_token); } catch { /* storage disabled */ }
}

export function clearTokens() {
  accessToken = null;
  session.user = null;
  try { localStorage.removeItem(REFRESH_KEY); } catch { /* storage disabled */ }
}

export function hasStoredSession() {
  try { return Boolean(localStorage.getItem(REFRESH_KEY)); } catch { return false; }
}

// refresh trades the stored refresh token for a new access token. Concurrent
// callers share one request. Resolves true on success.
export function refresh() {
  if (refreshInFlight) return refreshInFlight;
  let rt = null;
  try { rt = localStorage.getItem(REFRESH_KEY); } catch { /* storage disabled */ }
  if (!rt) return Promise.resolve(false);
  refreshInFlight = (async () => {
    try {
      setTokens(await request('POST', '/auth/refresh', { refresh_token: rt, device_name: DEVICE_NAME }, {}));
      return true;
    } catch (err) {
      // Only a refused token signs out; a network blip keeps the stored one.
      if (err instanceof ApiError && err.status === 401) clearTokens();
      return false;
    } finally {
      refreshInFlight = null;
    }
  })();
  return refreshInFlight;
}

export async function api(method, path, body, { headers } = {}) {
  try {
    return await request(method, path, body, { auth: true, headers });
  } catch (err) {
    if (!(err instanceof ApiError) || err.status !== 401) throw err;
    if (err.code === 'token_expired' && await refresh()) {
      try {
        return await request(method, path, body, { auth: true, headers });
      } catch (retryErr) {
        if (!(retryErr instanceof ApiError) || retryErr.status !== 401) throw retryErr;
      }
    }
    clearTokens();
    window.dispatchEvent(new Event('chorus:signed-out'));
    throw err;
  }
}

export function publicApi(method, path, body, { signal } = {}) {
  return request(method, path, body, { signal });
}

export async function authConfig() {
  const controller = new AbortController();
  let timer;
  const deadline = new Promise((_, reject) => {
    timer = setTimeout(() => {
      reject(new Error('Auth configuration request timed out.'));
      controller.abort();
    }, 3000);
  });
  try {
    return await Promise.race([publicApi('GET', '/auth/config', undefined, { signal: controller.signal }), deadline]);
  } finally {
    clearTimeout(timer);
  }
}

async function request(method, path, body, { auth = false, headers: extra = {}, signal }) {
  const headers = { ...extra, Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (auth && accessToken) headers.Authorization = `Bearer ${accessToken}`;
  let res;
  try {
    res = await fetch(`/api/v1${path}`, { method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body) });
  } catch {
    throw new ApiError(0, { message: "We couldn't reach QuestParty. Check your connection and try again." });
  }
  const data = res.status === 204 ? null : await res.json().catch(() => null);
  if (!res.ok) throw new ApiError(res.status, data?.error);
  return data;
}
