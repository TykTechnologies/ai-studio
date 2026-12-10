import { periodUnit } from '../../utils/budgetFormatter';
import { BUDGET_CODE_PATTERN } from '../../services/projectsService';

/** "$500.00 per month", or `none` when there is no amount (null). 0 is a real limit. */
export const formatBudget = (amount, period, none = 'No limit') => {
  if (amount === null || amount === undefined) return none;
  return `$${Number(amount).toFixed(2)} per ${periodUnit(period)}`;
};

/** Validates the Details step; returns { field: message }. */
export const validateDetails = ({ name, budget_code: code }) => {
  const errors = {};
  if (!name.trim()) errors.name = 'Name is required';
  if (!code.trim()) errors.budget_code = 'Budget code is required';
  else if (!BUDGET_CODE_PATTERN.test(code.trim()))
    errors.budget_code =
      'Letters, digits and . _ / - only, starting with a letter or digit, at most 64 characters';
  return errors;
};


/** Email addresses typed into an invite form: split on commas, spaces and new lines, lower-cased, once each. */
export const parseEmails = (text) =>
  Array.from(new Set((text || '').split(/[\s,;]+/).map((e) => e.trim().toLowerCase()).filter(Boolean)));
