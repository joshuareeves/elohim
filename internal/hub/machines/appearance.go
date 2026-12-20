package machines

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ChipColor is the color of a machine's reference chip: a name of the identity
// palette (docs/design/ui-style-guide.md §2), with the values of the API's
// ChipColor.
type ChipColor string

// chipColors is the identity palette in its default order.
var chipColors = [...]ChipColor{"aqua", "violet", "pink", "teal", "orchid", "mint", "magenta", "periwinkle"}

func isChipColor(candidate ChipColor) bool {
	for _, chipColor := range chipColors {
		if chipColor == candidate {
			return true
		}
	}
	return false
}

// LeastUsedChipColor returns the color for a new machine that names none: the
// one that occurs least in colorsInUse, which has one entry per registered
// machine, and the first in the palette's order on a tie. Register applies it
// itself; use this to show beforehand which one that will be.
func LeastUsedChipColor(colorsInUse []ChipColor) ChipColor {
	useCounts := make(map[ChipColor]int, len(chipColors))
	for _, chipColor := range colorsInUse {
		useCounts[chipColor]++
	}
	leastUsed := chipColors[0]
	for _, chipColor := range chipColors {
		if useCounts[chipColor] < useCounts[leastUsed] {
			leastUsed = chipColor
		}
	}
	return leastUsed
}

// leastUsedStoredChipColor is LeastUsedChipColor for the stored machines. It
// must be the transaction's first statement.
func leastUsedStoredChipColor(ctx context.Context, transaction *sql.Tx) (_ ChipColor, readError error) {
	// A write that changes nothing, so the transaction holds the write lock
	// (database.InTransaction), and no other registration counts the same
	// machines and takes the same color.
	rows, queryError := transaction.QueryContext(ctx, "UPDATE machines SET chip_color = chip_color RETURNING chip_color")
	if queryError != nil {
		return "", fmt.Errorf("reading the chip colors in use: %w", queryError)
	}
	defer func() {
		if closeError := rows.Close(); closeError != nil {
			readError = errors.Join(readError, fmt.Errorf("reading the chip colors in use: %w", closeError))
		}
	}()
	var colorsInUse []ChipColor
	for rows.Next() {
		var chipColor string
		if scanError := rows.Scan(&chipColor); scanError != nil {
			return "", fmt.Errorf("reading the chip colors in use: %w", scanError)
		}
		colorsInUse = append(colorsInUse, ChipColor(chipColor))
	}
	if rowsError := rows.Err(); rowsError != nil {
		return "", fmt.Errorf("reading the chip colors in use: %w", rowsError)
	}
	return LeastUsedChipColor(colorsInUse), nil
}

// Icon is the kind of machine that its icon shows, with the values of the
// API's MachineIcon.
type Icon string

// The icons.
const (
	IconRaspberryPi Icon = "raspberryPi"
	IconWindows     Icon = "windows"
	IconNAS         Icon = "nas"
	IconLinuxServer Icon = "linuxServer"
)

func isIcon(icon Icon) bool {
	return icon == IconRaspberryPi || icon == IconWindows || icon == IconNAS || icon == IconLinuxServer
}

// guessIcon returns the icon for a machine whose user chose none. report is
// what its agent said of it, untrusted, which only ever picks one of the
// icons; without one (nil) the platform decides.
func guessIcon(report *AgentReport, platform Platform) Icon {
	if report == nil {
		if platform == PlatformWindows {
			return IconWindows
		}
		return IconLinuxServer
	}
	switch {
	case strings.HasPrefix(report.HardwareModel, "Raspberry Pi"):
		return IconRaspberryPi
	case report.OS == "windows":
		return IconWindows
	case strings.EqualFold(report.OSID, "truenas"), strings.EqualFold(report.OSID, "unraid"):
		return IconNAS
	}
	return IconLinuxServer
}
