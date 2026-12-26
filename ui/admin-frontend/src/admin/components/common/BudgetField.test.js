import React, { useState } from "react";
import { render, screen, fireEvent, within } from "@testing-library/react";
import BudgetField from "./BudgetField";

// A stateful harness: the field is controlled.
const Harness = ({ initial, onValue, ...props }) => {
  const [value, setValue] = useState(initial);
  return (
    <BudgetField
      value={value}
      onChange={(v) => {
        setValue(v);
        onValue(v);
      }}
      testIdPrefix="b"
      {...props}
    />
  );
};

const chooseMode = (label) => {
  fireEvent.mouseDown(screen.getByRole("combobox"));
  fireEvent.click(within(screen.getByRole("listbox")).getByText(label));
};

describe("BudgetField", () => {
  it("treats no budget as 'No limit' and 0 as a real, blocking budget", () => {
    const onValue = jest.fn();
    render(<Harness initial={null} onValue={onValue} />);
    expect(screen.getByRole("combobox")).toHaveTextContent("No limit");
    expect(screen.queryByTestId("b-amount")).not.toBeInTheDocument();

    chooseMode("Fixed amount");
    expect(onValue).toHaveBeenLastCalledWith(0);
    expect(screen.getByTestId("b-help")).toHaveTextContent("A budget of 0: nothing may be spent");

    fireEvent.change(screen.getByTestId("b-amount"), { target: { value: "12.5" } });
    expect(onValue).toHaveBeenLastCalledWith(12.5);
    expect(screen.getByTestId("b-help")).toHaveTextContent("Requests are refused once");

    chooseMode("No limit");
    expect(onValue).toHaveBeenLastCalledWith(null);
  });

  it("does not say that requests are refused where the limit only alerts", () => {
    render(<Harness initial={5} onValue={jest.fn()} alertOnly />);
    expect(screen.getByTestId("b-help")).toHaveTextContent("requests are not refused");
    fireEvent.change(screen.getByTestId("b-amount"), { target: { value: "0" } });
    expect(screen.getByTestId("b-help")).toHaveTextContent("no requests are refused, and no alerts are sent");
  });

  it("shows an existing 0 as a fixed amount, not as no limit", () => {
    render(<Harness initial={0} onValue={jest.fn()} />);
    expect(screen.getByRole("combobox")).toHaveTextContent("Fixed amount");
    expect(screen.getByTestId("b-amount")).toHaveValue(0);
  });

  it("names the empty choice for new Apps", () => {
    render(<Harness initial={null} onValue={jest.fn()} emptyLabel="Default" emptyHelp="The team's default." />);
    expect(screen.getByRole("combobox")).toHaveTextContent("Default");
    expect(screen.getByTestId("b-help")).toHaveTextContent("The team's default.");
  });

  describe("period selector", () => {
    const PeriodHarness = ({ initialPeriod, onPeriod, ...props }) => {
      const [period, setPeriod] = useState(initialPeriod);
      return (
        <Harness
          initial={10}
          onValue={jest.fn()}
          period={period}
          onPeriodChange={(p) => {
            setPeriod(p);
            onPeriod(p);
          }}
          {...props}
        />
      );
    };
    const periodBox = () => screen.getByRole("combobox", { name: /^Period/ });
    const choosePeriod = (label) => {
      fireEvent.mouseDown(periodBox());
      fireEvent.click(within(screen.getByRole("listbox")).getByText(label));
    };

    it("shows unset as Monthly and sends the chosen period", () => {
      const onPeriod = jest.fn();
      render(<PeriodHarness initialPeriod="" onPeriod={onPeriod} />);
      expect(periodBox()).toHaveTextContent("Monthly");

      choosePeriod("Weekly");
      expect(onPeriod).toHaveBeenLastCalledWith("weekly");
      expect(periodBox()).toHaveTextContent("Weekly");

      choosePeriod("Daily");
      expect(onPeriod).toHaveBeenLastCalledWith("daily");
    });

    it("offers the unset choice by name when given (a new App takes its team's)", () => {
      const onPeriod = jest.fn();
      render(<PeriodHarness initialPeriod="" onPeriod={onPeriod} periodEmptyLabel="Team's period" />);
      expect(periodBox()).toHaveTextContent("Team's period");
      choosePeriod("Monthly");
      expect(onPeriod).toHaveBeenLastCalledWith("monthly");
      choosePeriod("Team's period");
      expect(onPeriod).toHaveBeenLastCalledWith("");
    });

    it("is hidden without a limit or without onPeriodChange", () => {
      const { unmount } = render(<Harness initial={null} onValue={jest.fn()} period="weekly" onPeriodChange={jest.fn()} />);
      expect(screen.queryByTestId("b-period")).not.toBeInTheDocument();
      unmount();
      render(<Harness initial={10} onValue={jest.fn()} />);
      expect(screen.queryByTestId("b-period")).not.toBeInTheDocument();
    });
  });
});
