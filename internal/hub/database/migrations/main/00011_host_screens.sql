-- How a machine is shown (spec m1/host-screens).
-- +goose Up
-- The color of the machine's reference chip, a ChipColor of the API. The hub
-- always sets it; the default is only what SQLite needs to add the column.
ALTER TABLE machines ADD COLUMN chip_color TEXT NOT NULL DEFAULT 'aqua';

-- The icon chosen in place of the hub's guess, a MachineIcon of the API; NULL
-- for the guess.
ALTER TABLE machines ADD COLUMN icon_override TEXT;

-- Each machine gets the color it would have had: the least-used one at its
-- registration, the first in default order on a tie. Without any choices that
-- is the palette over and over, in the order the machines were stored.
UPDATE machines SET chip_color = CASE numbered.place % 8
    WHEN 0 THEN 'aqua' WHEN 1 THEN 'violet' WHEN 2 THEN 'pink' WHEN 3 THEN 'teal'
    WHEN 4 THEN 'orchid' WHEN 5 THEN 'mint' WHEN 6 THEN 'magenta' ELSE 'periwinkle' END
FROM (SELECT id, ROW_NUMBER() OVER (ORDER BY rowid) - 1 AS place FROM machines) AS numbered
WHERE numbered.id = machines.id;
