package handlers

import "reflect"

// RouteTypes declares one /api/v1 route's wire types: the body it decodes
// (nil when it reads none) and the body it answers with (nil for a 204).
// Pattern is the router's own, "METHOD /api/v1/...", with the router's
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
// the contract generator publishes it as API_ROUTES, API_TYPES and
// API_REQUIRED (the request keys marked contract:"required"), and the
// integration tests compare each route's observed request and response
// types with it.
var APIRoutes = []RouteTypes{
	{"POST /api/v1/auth/register", typeFor[registerRequest](), typeFor[messageResponse]()},
	{"POST /api/v1/auth/login", typeFor[loginRequest](), typeFor[tokenJSON]()},
	{"POST /api/v1/auth/refresh", typeFor[refreshRequest](), typeFor[tokenJSON]()},
	{"POST /api/v1/auth/verify-email", typeFor[verifyEmailRequest](), typeFor[tokenJSON]()},
	{"POST /api/v1/auth/forgot-password", typeFor[forgotPasswordRequest](), typeFor[messageResponse]()},
	{"POST /api/v1/auth/reset-password", typeFor[resetPasswordRequest](), nil},
	{"POST /api/v1/auth/logout", nil, nil},
	{"GET /api/v1/auth/config", nil, typeFor[authConfigJSON]()},
	{"POST /api/v1/auth/google", typeFor[googleSignInRequest](), typeFor[tokenJSON]()},

	{"GET /api/v1/me", nil, typeFor[userJSON]()},
	{"DELETE /api/v1/me", typeFor[deleteAccountRequest](), nil},
	{"POST /api/v1/me/resend-verification", nil, typeFor[messageResponse]()},
	{"PUT /api/v1/me", typeFor[updateProfileRequest](), typeFor[userJSON]()},
	{"POST /api/v1/me/password", typeFor[changePasswordRequest](), nil},
	{"GET /api/v1/me/sessions", nil, typeFor[listResponse[sessionJSON]]()},
	{"DELETE /api/v1/me/sessions/{id}", nil, nil},
	{"GET /api/v1/me/google-calendar", nil, typeFor[calendarStatusResponse]()},
	{"POST /api/v1/me/google-calendar/connect", typeFor[calendarConnectRequest](), typeFor[calendarStatusResponse]()},
	{"DELETE /api/v1/me/google-calendar", nil, typeFor[calendarStatusResponse]()},
	{"GET /api/v1/me/google-calendar/calendars", nil, typeFor[myCalendarsResponse]()},

	{"GET /api/v1/households", nil, typeFor[listResponse[householdJSON]]()},
	{"POST /api/v1/households", typeFor[householdRequest](), typeFor[householdJSON]()},
	{"GET /api/v1/households/{householdID}", nil, typeFor[householdJSON]()},
	{"PUT /api/v1/households/{householdID}", typeFor[householdRequest](), typeFor[householdJSON]()},
	{"DELETE /api/v1/households/{householdID}", nil, nil},

	{"GET /api/v1/households/{householdID}/family-members", nil, typeFor[listResponse[memberResponse]]()},
	{"POST /api/v1/households/{householdID}/family-members", typeFor[createMemberRequest](), typeFor[memberResponse]()},
	{"GET /api/v1/households/{householdID}/family-members/birthdays", nil, typeFor[listResponse[birthdayJSON]]()},
	{"GET /api/v1/households/{householdID}/family-members/{memberID}", nil, typeFor[memberResponse]()},
	{"PUT /api/v1/households/{householdID}/family-members/{memberID}", typeFor[renameMemberRequest](), typeFor[memberResponse]()},
	{"DELETE /api/v1/households/{householdID}/family-members/{memberID}", nil, nil},
	{"PUT /api/v1/households/{householdID}/family-members/{memberID}/pin", typeFor[setMemberPinRequest](), typeFor[memberResponse]()},
	{"DELETE /api/v1/households/{householdID}/family-members/{memberID}/pin", nil, typeFor[memberResponse]()},
	{"PUT /api/v1/households/{householdID}/family-members/{memberID}/avatar", typeFor[setAvatarRequest](), typeFor[memberResponse]()},
	{"PUT /api/v1/households/{householdID}/family-members/{memberID}/birthday", typeFor[setBirthdayRequest](), typeFor[birthdayJSON]()},
	{"PUT /api/v1/households/{householdID}/family-members/{memberID}/word-age", typeFor[setWordAgeRequest](), typeFor[birthdayJSON]()},
	{"POST /api/v1/households/{householdID}/family-members/{memberID}/verify", typeFor[verifyMemberPinRequest](), typeFor[memberResponse]()},
	{"GET /api/v1/households/{householdID}/family-members/{memberID}/points-history", nil, typeFor[listResponse[pointsAwardJSON]]()},
	{"POST /api/v1/households/{householdID}/family-members/{memberID}/points-adjustments", typeFor[pointsAdjustmentRequest](), typeFor[memberResponse]()},
	{"GET /api/v1/households/{householdID}/family-members/{memberID}/stars-per-day", nil, typeFor[starsPerDayJSON]()},
	{"GET /api/v1/households/{householdID}/admin-pin", nil, typeFor[adminPinStatusResponse]()},
	{"PUT /api/v1/households/{householdID}/admin-pin", typeFor[adminPinRequest](), typeFor[adminPinStatusResponse]()},
	{"DELETE /api/v1/households/{householdID}/admin-pin", nil, nil},
	{"POST /api/v1/households/{householdID}/admin-pin/verify", typeFor[adminPinRequest](), typeFor[emptyBody]()},

	{"GET /api/v1/quest-library", nil, typeFor[listResponse[libraryQuestJSON]]()},
	{"GET /api/v1/households/{householdID}/quests", nil, typeFor[questListResponse]()},
	{"POST /api/v1/households/{householdID}/quests", typeFor[questRequest](), typeFor[questJSON]()},
	{"POST /api/v1/households/{householdID}/quests/from-library", typeFor[fromLibraryRequest](), typeFor[questJSON]()},
	{"GET /api/v1/households/{householdID}/quests/pending", nil, typeFor[listResponse[pendingCompletionJSON]]()},
	{"GET /api/v1/households/{householdID}/quests/{questID}", nil, typeFor[questJSON]()},
	{"PUT /api/v1/households/{householdID}/quests/{questID}", typeFor[questRequest](), typeFor[questJSON]()},
	{"DELETE /api/v1/households/{householdID}/quests/{questID}", nil, nil},
	{"POST /api/v1/households/{householdID}/quests/{questID}/accept", typeFor[questActionRequest](), typeFor[questJSON]()},
	{"POST /api/v1/households/{householdID}/quests/{questID}/abandon", typeFor[questActionRequest](), typeFor[questJSON]()},
	{"POST /api/v1/households/{householdID}/quests/{questID}/done", typeFor[doneRequest](), typeFor[questJSON]()},
	{"POST /api/v1/households/{householdID}/quests/{questID}/share", typeFor[shareRequest](), typeFor[questJSON]()},
	{"POST /api/v1/households/{householdID}/quest-completions/{completionID}/approve", typeFor[emptyBody](), typeFor[approveResponse]()},
	{"POST /api/v1/households/{householdID}/quest-completions/{completionID}/reject", typeFor[emptyBody](), typeFor[completionResponse]()},
	{"GET /api/v1/households/{householdID}/word-of-the-day", nil, typeFor[wordOfTheDayJSON]()},
	{"PUT /api/v1/households/{householdID}/word-of-the-day", typeFor[wordOfTheDayRequest](), typeFor[wordOfTheDayJSON]()},
	{"POST /api/v1/households/{householdID}/quest-schedules", typeFor[questScheduleRequest](), typeFor[questScheduleJSON]()},
	{"GET /api/v1/households/{householdID}/quest-schedules", nil, typeFor[listResponse[questScheduleJSON]]()},
	{"DELETE /api/v1/households/{householdID}/quest-schedules/{scheduleID}", nil, nil},
	{"POST /api/v1/households/{householdID}/vacations", typeFor[vacationRequest](), typeFor[vacationJSON]()},
	{"GET /api/v1/households/{householdID}/vacations", nil, typeFor[listResponse[vacationJSON]]()},
	{"DELETE /api/v1/households/{householdID}/vacations/{vacationID}", nil, nil},
	{"GET /api/v1/households/{householdID}/family-members/{memberID}/upcoming-quests", nil, typeFor[listResponse[upcomingQuestJSON]]()},

	{"GET /api/v1/reward-library", nil, typeFor[listResponse[libraryRewardJSON]]()},
	{"GET /api/v1/households/{householdID}/rewards", nil, typeFor[listResponse[rewardJSON]]()},
	{"POST /api/v1/households/{householdID}/rewards", typeFor[rewardRequest](), typeFor[rewardJSON]()},
	{"POST /api/v1/households/{householdID}/rewards/from-library", typeFor[fromLibraryRequest](), typeFor[rewardJSON]()},
	{"GET /api/v1/households/{householdID}/rewards/{rewardID}", nil, typeFor[rewardJSON]()},
	{"PUT /api/v1/households/{householdID}/rewards/{rewardID}", typeFor[rewardRequest](), typeFor[rewardJSON]()},
	{"DELETE /api/v1/households/{householdID}/rewards/{rewardID}", nil, nil},
	{"POST /api/v1/households/{householdID}/rewards/{rewardID}/redeem", typeFor[questActionRequest](), typeFor[rewardRedemptionJSON]()},
	{"GET /api/v1/households/{householdID}/family-members/{memberID}/reward-redemptions/pending", nil, typeFor[listResponse[rewardRedemptionJSON]]()},
	{"GET /api/v1/households/{householdID}/family-members/{memberID}/reward-history", nil, typeFor[listResponse[rewardRedemptionJSON]]()},
	{"GET /api/v1/households/{householdID}/reward-redemptions/pending", nil, typeFor[listResponse[pendingRedemptionJSON]]()},
	{"POST /api/v1/households/{householdID}/reward-redemptions/{redemptionID}/approve", typeFor[emptyBody](), typeFor[approveRedemptionResponse]()},
	{"POST /api/v1/households/{householdID}/reward-redemptions/{redemptionID}/reject", typeFor[emptyBody](), typeFor[redemptionResponse]()},

	{"GET /api/v1/households/{householdID}/combos", nil, typeFor[listResponse[comboJSON]]()},
	{"POST /api/v1/households/{householdID}/combos", typeFor[comboRequest](), typeFor[comboJSON]()},
	{"GET /api/v1/households/{householdID}/combos/{comboID}", nil, typeFor[comboJSON]()},
	{"PUT /api/v1/households/{householdID}/combos/{comboID}", typeFor[comboRequest](), typeFor[comboJSON]()},
	{"DELETE /api/v1/households/{householdID}/combos/{comboID}", nil, nil},

	{"GET /api/v1/households/{householdID}/calendar", nil, typeFor[householdCalendarJSON]()},
	{"PUT /api/v1/households/{householdID}/calendar", typeFor[setCalendarRequest](), typeFor[householdCalendarJSON]()},
	{"DELETE /api/v1/households/{householdID}/calendar", nil, nil},
	{"GET /api/v1/households/{householdID}/events", nil, typeFor[householdEntriesResponse]()},
	{"PUT /api/v1/households/{householdID}/calendar/entries/{eventID}/tags", typeFor[setTagsRequest](), typeFor[taggedEntryJSON]()},
}
