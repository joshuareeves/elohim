import createClient from "openapi-fetch";

import type { paths } from "./openapi.gen";

/**
 * The hub's API, typed from api/openapi.yaml. Use it for every API call
 * instead of `fetch`, so a contract change breaks the build rather than the
 * page. It targets the page's own origin (the hub, or Vite's dev proxy).
 */
export const api = createClient<paths>({ baseUrl: window.location.origin });
