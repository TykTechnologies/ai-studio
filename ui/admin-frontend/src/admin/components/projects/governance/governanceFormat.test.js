import {
  allocationState,
  currencyOf,
  dailyAmounts,
  defaultRange,
  formatCeiling,
  formatPeriodAmount,
  formatPeriodDates,
  formatSpend,
  isMixed,
  seriesCurrency,
} from './governanceFormat';

describe('governanceFormat', () => {
  it('prints one currency as one amount and several as the split, never added', () => {
    expect(formatSpend({})).toBe('$0.00');
    expect(formatSpend({ USD: 12.5 })).toBe('$12.50');
    expect(formatSpend({ EUR: 3 })).toBe('EUR 3.00');
    expect(formatSpend({ USD: 1, EUR: 2 })).toBe('EUR 2.00, USD 1.00');
    expect(isMixed({ USD: 1, EUR: 2 })).toBe(true);
    expect(isMixed({ USD: 1 })).toBe(false);
    expect(currencyOf({ USD: 1, EUR: 2 })).toBeNull();
    expect(currencyOf({})).toBe('');
  });

  it("prints period amounts in the period's currency", () => {
    const p = { spent_by_currency: { EUR: 5 }, monthly_budget: 100 };
    expect(formatPeriodAmount(40, p)).toBe('EUR 40.00');
    expect(formatPeriodAmount(null, p)).toBe('—');
    expect(formatCeiling(p)).toBe('EUR 100.00');
    expect(formatCeiling({ monthly_budget: null })).toBe('No ceiling');
    expect(formatCeiling({ monthly_budget: 0, spent_by_currency: {} })).toBe('$0.00');
  });

  it('marks members near (80%) and over their allocation', () => {
    expect(allocationState({ allocation: null, member_usage: 0 })).toBe('');
    expect(allocationState({ allocation: 100, member_usage: 79.9 })).toBe('');
    expect(allocationState({ allocation: 100, member_usage: 80 })).toBe('near');
    expect(allocationState({ allocation: 100, member_usage: 100 })).toBe('over');
    expect(allocationState({ allocation: 0, spent: 1, member_usage: 0 })).toBe('over');
    expect(allocationState({ allocation: 0, spent: 0, member_usage: 0 })).toBe('');
  });

  it('draws only days in the series currency', () => {
    const daily = [{ spent: {} }, { spent: { USD: 2 } }, { spent: { EUR: 1 } }];
    expect(seriesCurrency(daily)).toBeNull();
    expect(dailyAmounts(daily, 'USD')).toEqual([0, 2, null]);
    expect(dailyAmounts(daily, null)).toEqual([0, null, null]);
    expect(seriesCurrency([{ spent: { USD: 1 } }])).toBe('USD');
  });

  it('defaults to the 30 days up to today and shows period ends inclusive', () => {
    expect(defaultRange(new Date('2026-12-09T15:00:00Z'))).toEqual({
      start_date: '2026-11-10',
      end_date: '2026-12-09',
    });
    const dates = formatPeriodDates({ period_start: '2026-12-01T00:00:00Z', period_end: '2027-01-01T00:00:00Z' });
    expect(dates).toContain(new Date('2026-12-31T00:00:00Z').toLocaleDateString(undefined, { timeZone: 'UTC' }));
  });
});
