import { createRouter, createWebHistory, type RouterHistory } from "vue-router";

import AccountPage from "./pages/AccountPage.vue";
import AddHostPage from "./pages/AddHostPage.vue";
import HostPage from "./pages/HostPage.vue";
import HostsPage from "./pages/HostsPage.vue";
import NewZonePage from "./pages/NewZonePage.vue";
import NotFoundPage from "./pages/NotFoundPage.vue";
import OverviewPage from "./pages/OverviewPage.vue";
import SettingsPage from "./pages/SettingsPage.vue";
import ZonePage from "./pages/ZonePage.vue";

/**
 * The app's routes. The hub serves index.html for any unknown path, so
 * history mode works on reload; the catch-all renders the not-found page.
 * The fixture pages exercise the shared list and object page patterns, the
 * screen renderer and every panel type until real screens use them, and
 * show the live demo.
 */
export function createAppRouter(history: RouterHistory = createWebHistory()) {
  return createRouter({
    history,
    routes: [
      { path: "/", component: OverviewPage },
      { path: "/hosts", component: HostsPage },
      { path: "/hosts/new", component: AddHostPage },
      { path: "/hosts/:machineId", component: HostPage },
      { path: "/settings", component: SettingsPage },
      { path: "/settings/zones/new", component: NewZonePage },
      { path: "/settings/zones/:zoneId", component: ZonePage },
      { path: "/account", component: AccountPage },
      { path: "/fixtures/list", component: () => import("./pages/FixtureListPage.vue") },
      { path: "/fixtures/object/:id", component: () => import("./pages/FixtureObjectPage.vue") },
      { path: "/fixtures/screen/:id", component: () => import("./pages/FixtureScreenPage.vue") },
      { path: "/fixtures/panels", component: () => import("./pages/FixturePanelsPage.vue") },
      { path: "/fixtures/chart", component: () => import("./pages/FixtureChartPage.vue") },
      {
        path: "/fixtures/chart-cases",
        component: () => import("./pages/FixtureChartCasesPage.vue"),
      },
      { path: "/fixtures/demo", component: () => import("./pages/FixtureDemoPage.vue") },
      { path: "/:unknownPath(.*)*", component: NotFoundPage },
    ],
  });
}
