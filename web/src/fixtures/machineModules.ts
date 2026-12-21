import type { components } from "../api/openapi.gen";

type MachineModule = components["schemas"]["MachineModule"];

/**
 * What GET /api/v1/machines/{id}/modules answers for the two modules of the
 * host screen in internal/hub/screens/testdata/host-with-modules.json: a made-up
 * `backup` and `diagnostics`, both running, but for `changes` by module ID.
 */
export function machineModules(changes: Record<string, Partial<MachineModule>> = {}): {
  modules: MachineModule[];
} {
  const running = (id: string, title: string): MachineModule => ({
    id,
    title,
    version: "v0.3.0",
    available: true,
    stale: false,
    enabled: true,
    config: {},
    configSchema: { type: "object", properties: {} },
    state: "running",
    ...changes[id],
  });
  return { modules: [running("backup", "Backup"), running("diagnostics", "Diagnostics")] };
}
