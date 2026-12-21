// Minimal React Native type declarations for typechecking the Paseo client bundle
// without pulling the full react-native package into devDependencies.
// Paseo supplies the real react-native runtime (web, desktop, iOS, Android).
declare module "react-native" {
  import type { ComponentType, ReactNode } from "react";

  export type StyleProp<T> = T | readonly StyleProp<T>[] | false | null | undefined;

  export interface ViewStyle {
    flex?: number;
    flexDirection?: "row" | "column" | "row-reverse" | "column-reverse";
    flexWrap?: "wrap" | "nowrap" | "wrap-reverse";
    flexShrink?: number;
    flexGrow?: number;
    alignItems?: "flex-start" | "flex-end" | "center" | "stretch" | "baseline";
    alignSelf?: "auto" | "flex-start" | "flex-end" | "center" | "stretch" | "baseline";
    justifyContent?: "flex-start" | "flex-end" | "center" | "space-between" | "space-around" | "space-evenly";
    width?: number | `${number}%` | "auto";
    minWidth?: number | `${number}%`;
    maxWidth?: number | `${number}%`;
    height?: number | `${number}%` | "auto";
    minHeight?: number | `${number}%`;
    maxHeight?: number | `${number}%`;
    padding?: number;
    paddingHorizontal?: number;
    paddingVertical?: number;
    paddingTop?: number;
    paddingBottom?: number;
    paddingLeft?: number;
    paddingRight?: number;
    margin?: number;
    marginTop?: number;
    marginBottom?: number;
    gap?: number;
    borderWidth?: number;
    borderBottomWidth?: number;
    borderColor?: string;
    borderRadius?: number;
    borderStyle?: "solid" | "dotted" | "dashed";
    backgroundColor?: string;
    opacity?: number;
    overflow?: "visible" | "hidden" | "scroll";
  }

  export interface TextStyle extends ViewStyle {
    color?: string;
    fontSize?: number;
    lineHeight?: number;
    fontWeight?: "normal" | "bold" | "100" | "200" | "300" | "400" | "500" | "600" | "700" | "800" | "900";
    fontFamily?: string;
    fontVariant?: ("small-caps" | "oldstyle-nums" | "lining-nums" | "tabular-nums" | "proportional-nums")[];
    textAlign?: "auto" | "left" | "right" | "center" | "justify";
  }

  export interface ViewProps {
    style?: StyleProp<ViewStyle>;
    children?: ReactNode;
    testID?: string;
  }

  export interface TextProps {
    style?: StyleProp<TextStyle>;
    children?: ReactNode;
    numberOfLines?: number;
    selectable?: boolean;
    testID?: string;
  }

  export interface TextInputProps {
    value?: string;
    defaultValue?: string;
    placeholder?: string;
    placeholderTextColor?: string;
    editable?: boolean;
    secureTextEntry?: boolean;
    multiline?: boolean;
    autoCapitalize?: "none" | "sentences" | "words" | "characters";
    autoCorrect?: boolean;
    spellCheck?: boolean;
    onChangeText?: (text: string) => void;
    onFocus?: () => void;
    onBlur?: () => void;
    onSubmitEditing?: () => void;
    returnKeyType?: "done" | "go" | "next" | "search" | "send";
    style?: StyleProp<TextStyle>;
    testID?: string;
  }

  export interface ScrollViewProps extends ViewProps {
    contentContainerStyle?: StyleProp<ViewStyle>;
  }

  export interface PressableStateCallbackType {
    readonly pressed: boolean;
    readonly hovered?: boolean;
  }

  export interface PressableProps {
    style?: StyleProp<ViewStyle> | ((state: PressableStateCallbackType) => StyleProp<ViewStyle>);
    onPress?: () => void;
    disabled?: boolean;
    accessibilityRole?: "button" | "link" | "none" | "switch" | "checkbox" | "radio";
    accessibilityLabel?: string;
    accessibilityState?: { disabled?: boolean; selected?: boolean; checked?: boolean };
    children?: ReactNode | ((state: PressableStateCallbackType) => ReactNode);
    testID?: string;
  }

  export interface FlatListProps<ItemT = unknown> extends ViewProps {
    data: readonly ItemT[] | null | undefined;
    renderItem: (info: { item: ItemT; index: number }) => ReactNode;
    keyExtractor?: (item: ItemT, index: number) => string;
    keyboardShouldPersistTaps?: "always" | "never" | "handled";
    ItemSeparatorComponent?: ComponentType | null;
    ListHeaderComponent?: ReactNode;
    ListEmptyComponent?: ReactNode;
    contentContainerStyle?: StyleProp<ViewStyle>;
  }

  export const View: ComponentType<ViewProps>;
  export const Text: ComponentType<TextProps>;
  export const TextInput: ComponentType<TextInputProps>;
  export const Pressable: ComponentType<PressableProps>;
  export const ScrollView: ComponentType<ScrollViewProps>;
  export function FlatList<ItemT>(props: FlatListProps<ItemT>): ReactNode;
  export type ScrollView = unknown;
  export type FlatList<ItemT = unknown> = unknown;
  export type TextInput = unknown;
}
