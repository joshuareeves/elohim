import { VueQueryPlugin } from "@tanstack/vue-query";
import { createApp } from "vue";

import App from "./App.vue";
import { createAppRouter } from "./router";
import { createAppQueryClient } from "./screens/queryClient";
import "./style.css";

createApp(App)
  .use(createAppRouter())
  .use(VueQueryPlugin, { queryClient: createAppQueryClient() })
  .mount("#app");
