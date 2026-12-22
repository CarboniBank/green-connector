package quality

// techFor is the technology these tests' devices are: a photovoltaic array when they export, a consumption meter when
// they import (A1 `chk_dev_import_technology`).
func techFor(direction string) string {
	if direction == "IMPORT" {
		return "NONE"
	}
	return "SOLAR_PV"
}
