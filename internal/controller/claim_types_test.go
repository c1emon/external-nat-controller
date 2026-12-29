package controller

import "external-nat.clemon.icu/controller/internal/claim"

// Local names for the LB fixtures shared by the unit and envtest scenarios.
type (
	VIPReservationClaim       = claim.VIPReservationClaim
	VIPReservationClaimList   = claim.VIPReservationClaimList
	VIPReservationClaimSpec   = claim.VIPReservationClaimSpec
	VIPReservationClaimStatus = claim.VIPReservationClaimStatus
	ClaimReference            = claim.ClaimReference
)

var claimGV = claim.GroupVersion
