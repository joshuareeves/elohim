import type { Screen } from "../api/screen.gen";
import { machineModules } from "../fixtures/machineModules";
import type {
  CapabilityAnswer,
  CapabilityRequest,
  ScreenDataSources,
} from "../screens/dataSources";
import { HostScreen, hostSources } from "./hostScreen";
import declaration from "../../../internal/hub/screens/testdata/host-with-modules.json";

/**
 * The host screen as the hub serves it with two modules: `backup`, a made-up one
 * with a card on the Overview and a header action, and `diagnostics` as it
 * declares itself, with its section. A test of the hub writes it, and fails when
 * it's stale (internal/hub/screens/hostfixture_test.go).
 */
export const HostWithModulesScreen = declaration as unknown as Screen;

/** A capability's answer as the hub gives it. */
export function answer(result: unknown, durationMilliseconds = 23): CapabilityAnswer {
  return { result, durationMilliseconds };
}

/** What the made-up modules answer, unless the test says otherwise. */
function fixtureCapability({ module, capability }: CapabilityRequest): Promise<CapabilityAnswer> {
  if (module === "backup" && capability === "status")
    return Promise.resolve(answer({ ageSeconds: 7200 }));
  return Promise.reject(new Error(`The test runs no ${module} ${capability}.`));
}

/**
 * Data sources that serve the host screen with the two modules for every host,
 * and answer for the fixture hosts as `hostSources` does, with both modules in
 * the list of each host's modules, no events, and `backup`'s status; `overrides`
 * replace any of them.
 */
export function hostWithModulesSources(
  overrides: Partial<ScreenDataSources> = {},
): ScreenDataSources {
  const core = hostSources();
  return hostSources({
    fetchScreen: () => Promise.resolve(HostWithModulesScreen),
    fetchOperation: (request, signal) => {
      if (request.operation === "listMachineModules") return Promise.resolve(machineModules());
      if (request.operation === "listModuleEvents") return Promise.resolve({ events: [] });
      return core.fetchOperation(request, signal);
    },
    runCapability: fixtureCapability,
    ...overrides,
  });
}

export { HostScreen, machineModules };
