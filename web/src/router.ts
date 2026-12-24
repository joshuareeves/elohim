import {
  createRouter,
  createWebHistory,
  type RouteRecordRaw,
  type RouterHistory,
} from "vue-router";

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
 * Whether this is the development server, or the build that only the browser tests
 * use (npm run build:fixtures).
 */
const HasFixturePages = import.meta.env.DEV || import.meta.env.MODE === "fixtures";

/**
 * The fixture pages exercise the shared list and object page patterns, the
 * screen renderer and every panel type with made-up data. The build that the hub
 * has is without them (task fixture-pages-check): it leaves out what is only
 * behind a condition that it knows to be false.
 */
const fixtureRoutes: RouteRecordRaw[] = HasFixturePages
  ? [
      { path: "/fixtures/list", component: () => import("./pages/FixtureListPage.vue") },
      { path: "/fixtures/object/:id", component: () => import("./pages/FixtureObjectPage.vue") },
      { path: "/fixtures/screen", component: () => import("./pages/FixtureScreenPage.vue") },
      { path: "/fixtures/panels", component: () => import("./pages/FixturePanelsPage.vue") },
      { path: "/fixtures/chart", component: () => import("./pages/FixtureChartPage.vue") },
      {
        path: "/fixtures/chart-cases",
        component: () => import("./pages/FixtureChartCasesPage.vue"),
      },
    ]
  : [];

/**
 * The app's routes. The hub serves index.html for any unknown path, so
 * history mode works on reload; the catch-all renders the not-found page.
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
      ...fixtureRoutes,
      { path: "/:unknownPath(.*)*", component: NotFoundPage },
    ],
  });
}
