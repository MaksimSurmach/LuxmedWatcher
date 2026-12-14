// Pure schedule rules shared by the browser and Telegram shells. No DOM access,
// so the grouping and request shape can be exercised directly from node.

export const timeZone = 'Europe/Warsaw';
export const periods = Object.freeze(['all', 'am', 'pm', 'eve']);

const warsawDay = new Intl.DateTimeFormat('en-CA', { timeZone, year: 'numeric', month: '2-digit', day: '2-digit' });

// Calendar day in Warsaw for an RFC 3339 instant, formatted YYYY-MM-DD.
export function warsawDate(value) {
  const parts = Object.fromEntries(warsawDay.formatToParts(new Date(value)).map(({ type, value: v }) => [type, v]));
  return `${parts.year}-${parts.month}-${parts.day}`;
}

export function emptySelection(WatchID = 0) {
  return { WatchID, DoctorID: undefined, FacilityID: undefined, Period: 'all', Day: '' };
}

export const filtersActive = (selection) => selection.DoctorID !== undefined || selection.FacilityID !== undefined ||
  selection.Period !== 'all' || selection.Day !== '';

// Omitted DoctorID/FacilityID mean "any"; an explicit 0 means "not specified".
// A continuation repeats the same filters, including the resolved WatchID.
export function requestBody(selection, after) {
  const body = {};
  if (selection.WatchID > 0) body.WatchID = selection.WatchID;
  if (Number.isInteger(selection.DoctorID) && selection.DoctorID >= 0) body.DoctorID = selection.DoctorID;
  if (Number.isInteger(selection.FacilityID) && selection.FacilityID >= 0) body.FacilityID = selection.FacilityID;
  if (periods.includes(selection.Period) && selection.Period !== 'all') body.Period = selection.Period;
  if (/^\d{4}-\d{2}-\d{2}$/.test(selection.Day)) body.Day = selection.Day;
  if (after) body.After = { View: String(after.View), Offset: Number(after.Offset) };
  return body;
}

// A row merges times only when a reliable facility ID says they are the same
// place: the same doctor ID, or no doctor at all. Text alone never merges rows.
function rowKey(slot) {
  const facility = Number(slot.FacilityID) > 0;
  if (facility && Number(slot.DoctorID) > 0) return `d${slot.DoctorID}:f${slot.FacilityID}:${slot.Address ?? ''}`;
  if (facility && !slot.Doctor) return `d0:f${slot.FacilityID}:${slot.Address ?? ''}`;
  return `slot:${slot.ID}`;
}

const byTime = (a, b) => Date.parse(a.DateTime) - Date.parse(b.DateTime) || a.ID - b.ID;

// Day → doctor and address → times. Days ascend, rows follow their first time,
// and a slot repeated across pages appears once.
export function groupSlots(slots) {
  const days = [];
  const seen = new Set();
  let index;
  for (const slot of [...slots].sort(byTime)) {
    if (seen.has(slot.ID)) continue;
    seen.add(slot.ID);
    const date = warsawDate(slot.DateTime);
    let day = days.at(-1);
    if (day?.date !== date) {
      days.push(day = { date, rows: [] });
      index = new Map();
    }
    const key = rowKey(slot);
    let row = index.get(key);
    if (!row) {
      row = { key, slot, slots: [] };
      index.set(key, row);
      day.rows.push(row);
    }
    row.slots.push(slot);
  }
  return days;
}

// How many matching times of the last shown day are still on later pages.
export function remainingInDay(days, slots) {
  if (!slots.length) return 0;
  const last = warsawDate([...slots].sort(byTime).at(-1).DateTime);
  const total = days.find(day => day.Date === last)?.Count ?? 0;
  const shown = new Set(slots.filter(slot => warsawDate(slot.DateTime) === last).map(slot => slot.ID)).size;
  return Math.max(0, total - shown);
}

// Nearby upcoming times of the same search, offered when a time disappears.
export function neighbours(slots, taken, limit = 3, now = Date.now()) {
  const at = Date.parse(taken.DateTime);
  return slots
    .filter(slot => slot.ID !== taken.ID && slot.WatchID === taken.WatchID && Date.parse(slot.DateTime) > now)
    .sort((a, b) => Math.abs(Date.parse(a.DateTime) - at) - Math.abs(Date.parse(b.DateTime) - at) || byTime(a, b))
    .slice(0, limit)
    .sort(byTime);
}
