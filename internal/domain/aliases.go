// Package domain keeps internal adapters source-compatible with the public model.
package domain

import "github.com/maksimsurmach/luxmed-watcher/watcher/model"

type UserStatus = model.UserStatus
type UserRole = model.UserRole
type AccountStatus = model.AccountStatus
type WatchStatus = model.WatchStatus
type DoctorMode = model.DoctorMode
type FacilityMode = model.FacilityMode
type HistoryStatus = model.HistoryStatus
type NotificationStatus = model.NotificationStatus
type RatingSettings = model.RatingSettings
type RatingChanges = model.RatingChanges
type DoctorRating = model.DoctorRating
type User = model.User
type CredentialRevisions = model.CredentialRevisions
type InviteCode = model.InviteCode
type LuxMedAccount = model.LuxMedAccount
type TimeWindow = model.TimeWindow
type Watch = model.Watch
type Appointment = model.Appointment
type AppointmentHistory = model.AppointmentHistory
type NotificationHistory = model.NotificationHistory
type City = model.City
type Service = model.Service
type Procedure = model.Procedure
type Doctor = model.Doctor
type Facility = model.Facility
type DoctorsAndFacilities = model.DoctorsAndFacilities

const UserStatusPendingInvite = model.UserStatusPendingInvite
const UserStatusActive = model.UserStatusActive
const UserStatusBlocked = model.UserStatusBlocked
const UserRoleUser = model.UserRoleUser
const UserRoleAdmin = model.UserRoleAdmin
const AccountStatusNotConfigured = model.AccountStatusNotConfigured
const AccountStatusActive = model.AccountStatusActive
const AccountStatusAuthFailed = model.AccountStatusAuthFailed
const AccountStatusMFARequired = model.AccountStatusMFARequired
const AccountStatusDisabled = model.AccountStatusDisabled
const WatchStatusActive = model.WatchStatusActive
const WatchStatusPaused = model.WatchStatusPaused
const WatchStatusDeleted = model.WatchStatusDeleted
const DoctorModeAny = model.DoctorModeAny
const DoctorModeExact = model.DoctorModeExact
const FacilityModeAll = model.FacilityModeAll
const FacilityModeSelected = model.FacilityModeSelected
const HistoryStatusNew = model.HistoryStatusNew
const HistoryStatusSeenAgain = model.HistoryStatusSeenAgain
const HistoryStatusNotified = model.HistoryStatusNotified
const HistoryStatusExpired = model.HistoryStatusExpired
const HistoryStatusHidden = model.HistoryStatusHidden
const NotificationStatusSent = model.NotificationStatusSent
const NotificationStatusFailed = model.NotificationStatusFailed

type Booking = model.Booking

func NormalizeAppointmentAddress(s string) string { return model.NormalizeAppointmentAddress(s) }
