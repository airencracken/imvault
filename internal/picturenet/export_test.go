// SPDX-License-Identifier: AGPL-3.0-or-later

package picturenet

// Split is split, for the tests that compare it with the reference.
func (w *Words) Split(text string) []int { return w.split(text) }
