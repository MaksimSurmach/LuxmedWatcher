package model

import "slices"

// DoctorRules are scoped to one saved search. Favorites are highlights until OnlyFavorites is enabled.
type DoctorRules struct {
	Favorites     []int
	Excluded      []int
	OnlyFavorites bool
}

func (r DoctorRules) Active() bool {
	return r.OnlyFavorites || len(r.Favorites)+len(r.Excluded) > 0
}

func (r DoctorRules) Equal(other DoctorRules) bool {
	return r.OnlyFavorites == other.OnlyFavorites && slices.Equal(r.Favorites, other.Favorites) && slices.Equal(r.Excluded, other.Excluded)
}

func (r DoctorRules) Valid(exact *int) bool {
	if (exact != nil && r.Active()) || (r.OnlyFavorites && len(r.Favorites) == 0) || len(r.Favorites)+len(r.Excluded) > 100 {
		return false
	}
	seen := map[int]bool{}
	for _, list := range [][]int{r.Favorites, r.Excluded} {
		for _, id := range list {
			if id <= 0 || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	return true
}

// Allows rejects unidentified doctors whenever inclusion or exclusion requires a known identity.
func (r DoctorRules) Allows(id int) bool {
	if !r.OnlyFavorites && len(r.Excluded) == 0 {
		return true
	}
	return id > 0 && !slices.Contains(r.Excluded, id) && (!r.OnlyFavorites || slices.Contains(r.Favorites, id))
}
