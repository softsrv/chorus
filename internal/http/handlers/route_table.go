package handlers

import "reflect"

// RouteTypes declares one /api/v1 route's wire types: the body it decodes
// (nil when it reads none) and the body it answers with (nil for a 204).
// Pattern is the router's own, minus the /api/v1 prefix, with the router's
// wildcard names.
//
// The error envelope (respond.ErrorBody) is the answer of every route on
// failure and is not repeated per route; it is published through API_FIELDS.
type RouteTypes struct {
	Pattern  string
	Request  reflect.Type
	Response reflect.Type
}

func typeFor[T any]() reflect.Type { return reflect.TypeFor[T]() }

// APIRoutes is the one owner of each /api/v1 route and the wire types it
// reads and writes. NewRouter panics at startup unless the routes it
// registers are exactly these (HEAD aliases of GET routes are not listed),
// the contract generator publishes it as API_ROUTES and API_TYPES, and the
// integration tests compare each route's observed request and response
// types with it.
var APIRoutes = []RouteTypes{
	{"POST /auth/register", typeFor[registerRequest](), typeFor[messageResponse]()},
	{"POST /auth/login", typeFor[loginRequest](), typeFor[tokenJSON]()},
	{"POST /auth/refresh", typeFor[refreshRequest](), typeFor[tokenJSON]()},
	{"POST /auth/verify-email", typeFor[verifyEmailRequest](), typeFor[tokenJSON]()},
	{"POST /auth/forgot-password", typeFor[forgotPasswordRequest](), typeFor[messageResponse]()},
	{"POST /auth/reset-password", typeFor[resetPasswordRequest](), nil},
	{"POST /auth/logout", nil, nil},
	{"GET /auth/config", nil, typeFor[authConfigJSON]()},
	{"POST /auth/google", typeFor[googleSignInRequest](), typeFor[tokenJSON]()},

	{"GET /me", nil, typeFor[userJSON]()},
	{"DELETE /me", typeFor[deleteAccountRequest](), nil},
	{"POST /me/resend-verification", nil, typeFor[messageResponse]()},
	{"PUT /me", typeFor[updateProfileRequest](), typeFor[userJSON]()},
	{"POST /me/password", typeFor[changePasswordRequest](), nil},
	{"GET /me/sessions", nil, typeFor[listResponse[sessionJSON]]()},
	{"DELETE /me/sessions/{id}", nil, nil},
	{"GET /me/google-calendar", nil, typeFor[calendarStatusResponse]()},
	{"POST /me/google-calendar/connect", typeFor[calendarConnectRequest](), typeFor[calendarStatusResponse]()},
	{"DELETE /me/google-calendar", nil, typeFor[calendarStatusResponse]()},
	{"GET /me/google-calendar/calendars", nil, typeFor[myCalendarsResponse]()},

	{"GET /households", nil, typeFor[listResponse[householdJSON]]()},
	{"POST /households", typeFor[householdRequest](), typeFor[householdJSON]()},
	{"GET /households/{householdID}", nil, typeFor[householdJSON]()},
	{"PUT /households/{householdID}", typeFor[householdRequest](), typeFor[householdJSON]()},
	{"DELETE /households/{householdID}", nil, nil},

	{"GET /households/{householdID}/family-members", nil, typeFor[listResponse[memberResponse]]()},
	{"POST /households/{householdID}/family-members", typeFor[createMemberRequest](), typeFor[memberResponse]()},
	{"GET /households/{householdID}/family-members/birthdays", nil, typeFor[listResponse[birthdayJSON]]()},
	{"GET /households/{householdID}/family-members/{memberID}", nil, typeFor[memberResponse]()},
	{"PUT /households/{householdID}/family-members/{memberID}", typeFor[renameMemberRequest](), typeFor[memberResponse]()},
	{"DELETE /households/{householdID}/family-members/{memberID}", nil, nil},
	{"PUT /households/{householdID}/family-members/{memberID}/pin", typeFor[setMemberPinRequest](), typeFor[memberResponse]()},
	{"DELETE /households/{householdID}/family-members/{memberID}/pin", nil, typeFor[memberResponse]()},
	{"PUT /households/{householdID}/family-members/{memberID}/avatar", typeFor[setAvatarRequest](), typeFor[memberResponse]()},
	{"PUT /households/{householdID}/family-members/{memberID}/birthday", typeFor[setBirthdayRequest](), typeFor[birthdayJSON]()},
	{"POST /households/{householdID}/family-members/{memberID}/verify", typeFor[verifyMemberPinRequest](), typeFor[memberResponse]()},
	{"GET /households/{householdID}/family-members/{memberID}/points-history", nil, typeFor[listResponse[pointsAwardJSON]]()},
	{"POST /households/{householdID}/family-members/{memberID}/points-adjustments", typeFor[pointsAdjustmentRequest](), typeFor[memberResponse]()},
	{"GET /households/{householdID}/admin-pin", nil, typeFor[adminPinStatusResponse]()},
	{"PUT /households/{householdID}/admin-pin", typeFor[adminPinRequest](), typeFor[adminPinStatusResponse]()},
	{"DELETE /households/{householdID}/admin-pin", nil, nil},
	{"POST /households/{householdID}/admin-pin/verify", typeFor[adminPinRequest](), typeFor[emptyBody]()},

	{"GET /quest-library", nil, typeFor[listResponse[libraryQuestJSON]]()},
	{"GET /households/{householdID}/quests", nil, typeFor[questListResponse]()},
	{"POST /households/{householdID}/quests", typeFor[questRequest](), typeFor[questJSON]()},
	{"POST /households/{householdID}/quests/from-library", typeFor[fromLibraryRequest](), typeFor[questJSON]()},
	{"GET /households/{householdID}/quests/pending", nil, typeFor[listResponse[pendingCompletionJSON]]()},
	{"GET /households/{householdID}/quests/{questID}", nil, typeFor[questJSON]()},
	{"PUT /households/{householdID}/quests/{questID}", typeFor[questRequest](), typeFor[questJSON]()},
	{"DELETE /households/{householdID}/quests/{questID}", nil, nil},
	{"POST /households/{householdID}/quests/{questID}/accept", typeFor[questActionRequest](), typeFor[questJSON]()},
	{"POST /households/{householdID}/quests/{questID}/abandon", typeFor[questActionRequest](), typeFor[questJSON]()},
	{"POST /households/{householdID}/quests/{questID}/done", typeFor[questActionRequest](), typeFor[questJSON]()},
	{"POST /households/{householdID}/quests/{questID}/share", typeFor[shareRequest](), typeFor[questJSON]()},
	{"POST /households/{householdID}/quest-completions/{completionID}/approve", typeFor[emptyBody](), typeFor[approveResponse]()},
	{"POST /households/{householdID}/quest-completions/{completionID}/reject", typeFor[emptyBody](), typeFor[completionResponse]()},
	{"GET /households/{householdID}/word-of-the-day", nil, typeFor[wordOfTheDayJSON]()},
	{"PUT /households/{householdID}/word-of-the-day", typeFor[wordOfTheDayRequest](), typeFor[wordOfTheDayJSON]()},
	{"POST /households/{householdID}/quest-schedules", typeFor[questScheduleRequest](), typeFor[questScheduleJSON]()},
	{"GET /households/{householdID}/quest-schedules", nil, typeFor[listResponse[questScheduleJSON]]()},
	{"DELETE /households/{householdID}/quest-schedules/{scheduleID}", nil, nil},
	{"POST /households/{householdID}/vacations", typeFor[vacationRequest](), typeFor[vacationJSON]()},
	{"GET /households/{householdID}/vacations", nil, typeFor[listResponse[vacationJSON]]()},
	{"DELETE /households/{householdID}/vacations/{vacationID}", nil, nil},
	{"GET /households/{householdID}/family-members/{memberID}/upcoming-quests", nil, typeFor[listResponse[upcomingQuestJSON]]()},

	{"GET /reward-library", nil, typeFor[listResponse[libraryRewardJSON]]()},
	{"GET /households/{householdID}/rewards", nil, typeFor[listResponse[rewardJSON]]()},
	{"POST /households/{householdID}/rewards", typeFor[rewardRequest](), typeFor[rewardJSON]()},
	{"POST /households/{householdID}/rewards/from-library", typeFor[fromLibraryRequest](), typeFor[rewardJSON]()},
	{"GET /households/{householdID}/rewards/{rewardID}", nil, typeFor[rewardJSON]()},
	{"PUT /households/{householdID}/rewards/{rewardID}", typeFor[rewardRequest](), typeFor[rewardJSON]()},
	{"DELETE /households/{householdID}/rewards/{rewardID}", nil, nil},
	{"POST /households/{householdID}/rewards/{rewardID}/redeem", typeFor[questActionRequest](), typeFor[rewardRedemptionJSON]()},
	{"GET /households/{householdID}/family-members/{memberID}/reward-redemptions/pending", nil, typeFor[listResponse[rewardRedemptionJSON]]()},
	{"GET /households/{householdID}/family-members/{memberID}/reward-history", nil, typeFor[listResponse[rewardRedemptionJSON]]()},
	{"GET /households/{householdID}/reward-redemptions/pending", nil, typeFor[listResponse[pendingRedemptionJSON]]()},
	{"POST /households/{householdID}/reward-redemptions/{redemptionID}/approve", typeFor[emptyBody](), typeFor[approveRedemptionResponse]()},
	{"POST /households/{householdID}/reward-redemptions/{redemptionID}/reject", typeFor[emptyBody](), typeFor[redemptionResponse]()},

	{"GET /households/{householdID}/combos", nil, typeFor[listResponse[comboJSON]]()},
	{"POST /households/{householdID}/combos", typeFor[comboRequest](), typeFor[comboJSON]()},
	{"GET /households/{householdID}/combos/{comboID}", nil, typeFor[comboJSON]()},
	{"PUT /households/{householdID}/combos/{comboID}", typeFor[comboRequest](), typeFor[comboJSON]()},
	{"DELETE /households/{householdID}/combos/{comboID}", nil, nil},

	{"GET /households/{householdID}/calendar", nil, typeFor[householdCalendarJSON]()},
	{"PUT /households/{householdID}/calendar", typeFor[setCalendarRequest](), typeFor[householdCalendarJSON]()},
	{"DELETE /households/{householdID}/calendar", nil, nil},
	{"GET /households/{householdID}/events", nil, typeFor[householdEntriesResponse]()},
	{"PUT /households/{householdID}/calendar/entries/{eventID}/tags", typeFor[setTagsRequest](), typeFor[taggedEntryJSON]()},
}
