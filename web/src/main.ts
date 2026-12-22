import { createApp } from "vue";

import { api, userPresence } from "./api/client";
import App from "./App.vue";
import { createAppRouter } from "./router";
import { createSession, sessionKey } from "./session/session";
import "./style.css";

const session = createSession(api, userPresence);
session.start();
createApp(App).use(createAppRouter()).provide(sessionKey, session).mount("#app");
