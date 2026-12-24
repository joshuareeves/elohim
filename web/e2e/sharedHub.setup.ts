import { test as setup } from "@playwright/test";

import { FixturePagesHub, setUpHub, SharedSessionPath } from "./support";

setup(
  "the shared hub gets its first user, whose session every test uses",
  async ({ request, baseURL }) => {
    const setupToken = process.env.ELOHIM_SHARED_SETUP_TOKEN;
    if (setupToken === undefined) throw new Error("the shared hub logged no setup token");
    await setUpHub(request, baseURL ?? "", setupToken);
    await request.storageState({ path: SharedSessionPath });
  },
);

setup(
  "the hub with the fixture pages gets its first user, whose session their tests use",
  async ({ request }) => {
    const setupToken = process.env.ELOHIM_FIXTURE_PAGES_SETUP_TOKEN;
    if (setupToken === undefined)
      throw new Error("the hub with the fixture pages logged no setup token");
    await setUpHub(request, FixturePagesHub.baseURL, setupToken);
    await request.storageState({ path: FixturePagesHub.storageState });
  },
);
