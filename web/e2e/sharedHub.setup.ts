import { test as setup } from "@playwright/test";

import { setUpHub, SharedSessionPath } from "./support";

setup(
  "the shared hub gets its first user, whose session every test uses",
  async ({ request, baseURL }) => {
    const setupToken = process.env.ELOHIM_SHARED_SETUP_TOKEN;
    if (setupToken === undefined) throw new Error("the shared hub logged no setup token");
    await setUpHub(request, baseURL ?? "", setupToken);
    await request.storageState({ path: SharedSessionPath });
  },
);
