package httpserver

import (
	"context"

	"elohim/internal/hub/machines"
)

// GetMeterThresholds returns the hub's constants, so that the UI needs no copy.
func (operations) GetMeterThresholds(context.Context, GetMeterThresholdsRequestObject) (GetMeterThresholdsResponseObject, error) {
	return GetMeterThresholds200JSONResponse{
		Memory: RatioThresholds{Warning: machines.MemoryWarningRatio, Critical: machines.MemoryCriticalRatio},
		Disk:   RatioThresholds{Warning: machines.DiskWarningRatio, Critical: machines.DiskCriticalRatio},
	}, nil
}

// GetOverview sums up all machines.
func (operations operations) GetOverview(ctx context.Context, _ GetOverviewRequestObject) (GetOverviewResponseObject, error) {
	overview, overviewError := operations.machines.Overview(ctx, operations.releaseVersion())
	if overviewError != nil {
		return nil, overviewError
	}
	problems := make([]MachineProblem, 0, len(overview.NeedsAttention))
	for _, problem := range overview.NeedsAttention {
		problems = append(problems, MachineProblem{Machine: machineReference(problem.Machine), Condition: machineCondition(problem.Condition)})
	}
	return GetOverview200JSONResponse{
		Counts: MachineCounts{
			Total:         overview.MachineCount,
			Down:          overview.HealthCounts[machines.HealthDown],
			Critical:      overview.HealthCounts[machines.HealthCritical],
			Warning:       overview.HealthCounts[machines.HealthWarning],
			Informational: overview.HealthCounts[machines.HealthInformational],
			Healthy:       overview.HealthCounts[machines.HealthHealthy],
		},
		NeedsAttention: problems,
		HotSpots: HotSpots{
			Cpu: hotSpot(overview.BusiestCPU), Disk: hotSpot(overview.FullestDisk), Temperature: hotSpot(overview.HottestSensor),
		},
		MetricsUnavailable: overview.MetricsUnavailable,
	}, nil
}

// machineReference returns what the API has of a machine where another object
// points at it.
func machineReference(machine machines.Machine) MachineReference {
	return MachineReference{Id: machine.ID, DisplayName: machine.DisplayName, ChipColor: ChipColor(machine.ChipColor)}
}

// hotSpot returns spot as the API has it, or nil if there is none.
func hotSpot(spot *machines.HotSpot) *HotSpot {
	if spot == nil {
		return nil
	}
	return &HotSpot{Machine: machineReference(spot.Machine), Meter: meterEntry(spot.Meter)}
}

// machineMeters returns meters as the API has them; those without a current
// value are absent.
func machineMeters(meters machines.Meters) MachineMeters {
	return MachineMeters{
		Cpu: optionalMeter(meters.CPU), Memory: optionalMeter(meters.Memory),
		Disk: optionalMeter(meters.FullestDisk), Temperature: optionalMeter(meters.WorstSensor),
	}
}

func optionalMeter(meter *machines.Meter) *Meter {
	if meter == nil {
		return nil
	}
	return new(meterEntry(*meter))
}

func meterEntry(meter machines.Meter) Meter {
	return Meter{Value: meter.Value, State: MeterState(meter.State), Name: unlessEmpty(meter.Name)}
}
