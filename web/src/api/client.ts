import createClient, { type Client } from "openapi-fetch";

import { createUserPresence, type UserPresence } from "../session/userPresence";
import type { paths } from "./openapi.gen";

/** On a request, says that the user is there: only then does it keep their session going. */
const UserPresentHeader = "Elohim-User-Present";

/**
 * Makes a client of the hub's API that says on every request whether the user is
 * there. The app has one, `api`; tests make theirs, with a `fetch` of their own.
 */
export function createHubClient(
  presence: UserPresence,
  send: (request: Request) => Promise<Response> = (request) => fetch(request),
): Client<paths> {
  const client = createClient<paths>({ baseUrl: window.location.origin, fetch: send });
  client.use({
    onRequest({ request }) {
      if (presence.isPresent()) request.headers.set(UserPresentHeader, "true");
    },
  });
  return client;
}

/** Whether somebody is at this page. */
export const userPresence = createUserPresence(window);

/**
 * The hub's API, typed from api/openapi.yaml. Use it for every API call
 * instead of `fetch`, so a contract change breaks the build rather than the
 * page. It targets the page's own origin (the hub, or Vite's dev proxy).
 */
export const api = createHubClient(userPresence);
