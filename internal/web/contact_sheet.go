// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import "imvault/internal/models"

type contactSheetView struct {
	base
	Album      *models.Album
	Files      []*models.File
	Pagination paginationView
	Back       string
}
